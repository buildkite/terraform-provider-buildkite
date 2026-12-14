package buildkite

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	gcpKMS "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
	"github.com/MakeNowJust/heredoc"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	awsKMS "github.com/aws/aws-sdk-go-v2/service/kms"
	awsKMSTypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/buildkite/go-pipeline"
	"github.com/buildkite/go-pipeline/signature"
	"github.com/buildkite/interpolate"
	"github.com/buildkite/terraform-provider-buildkite/internal/datasourcevalidator"
	gax "github.com/googleapis/gax-go/v2"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"google.golang.org/api/option"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"gopkg.in/yaml.v3"
)

type signedPipelineStepsDataSource struct {
	client *Client

	// gcpKMSOptions is always nil in production. Unlike the AWS SDK (which honors
	// AWS_ENDPOINT_URL_KMS), the GCP KMS client has no environment variable for
	// redirecting API calls, so tests inject option.WithEndpoint via this field
	// instead to point the client at a local mock server.
	gcpKMSOptions []option.ClientOption
}

type signedPipelineStepsDatasourceModel struct {
	UnsignedSteps types.String `tfsdk:"unsigned_steps"`
	Repository    types.String `tfsdk:"repository"`
	JWKS          types.String `tfsdk:"jwks"`
	JWKSFile      types.String `tfsdk:"jwks_file"`
	JWKSKeyID     types.String `tfsdk:"jwks_key_id"`
	AWSKMSKey     types.String `tfsdk:"aws_kms_key"`
	GCPKMSKey     types.String `tfsdk:"gcp_kms_key"`
	Steps         types.String `tfsdk:"steps"`
}

func newSignedPipelineStepsDataSource() datasource.DataSource {
	return &signedPipelineStepsDataSource{}
}

func (s *signedPipelineStepsDataSource) Metadata(
	ctx context.Context,
	req datasource.MetadataRequest,
	resp *datasource.MetadataResponse,
) {
	resp.TypeName = req.ProviderTypeName + "_signed_pipeline_steps"
}

func (s *signedPipelineStepsDataSource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData != nil {
		s.client = req.ProviderData.(*Client)
	}
}

func (s *signedPipelineStepsDataSource) Schema(
	ctx context.Context,
	req datasource.SchemaRequest,
	resp *datasource.SchemaResponse,
) {
	resp.Schema = schema.Schema{
		Description: "Sign pipeline steps with a JWKS, AWS KMS, or Google Cloud KMS key.",
		MarkdownDescription: heredoc.Docf(
			`
				Use this data source to sign pipeline steps with a JWKS, AWS KMS, or Google Cloud KMS
				key. Configure exactly one of %s, %s, %s, or %s. Configure the agents that run these
				steps to use the corresponding verification key. You can then use the signed steps
				in a %s resource.

				See [RFC 7517](https://datatracker.ietf.org/doc/html/rfc7517) for more information
				about the JWKS format.

				See the Buildkite [documentation](https://buildkite.com/docs/agent/self-hosted/security/signed-pipelines)
				for more info about signed pipelines.

				Use ES512 for new keys. Avoid EdDSA. Recent advances in cryptanalysis may have
				weakened the 256-bit elliptic curve it uses.

				Note that the ES512 and PS512 signature algorithms are nondeterministic. The
				signature changes on each run. A pipeline that uses these steps shows a diff
				on each plan.

				ML-DSA keys aren't supported for signing yet. The Buildkite agent doesn't sign
				with them either.
			`,
			"`jwks`", "`jwks_file`", "`aws_kms_key`", "`gcp_kms_key`",
			"`buildkite_pipeline`",
		),
		Attributes: map[string]schema.Attribute{
			"unsigned_steps": schema.StringAttribute{
				Description: "The steps to sign in YAML format.",
				Required:    true,
			},
			"repository": schema.StringAttribute{
				Description: "The repository that will be checked out in a build of the pipeline.",
				Required:    true,
			},
			"aws_kms_key": schema.StringAttribute{
				Description: "The ID, ARN, or alias of an AWS KMS ECC_NIST_P256 (ES256) or ECC_NIST_P384 (ES384) key with SIGN_VERIFY usage. Terraform uses the AWS SDK's own default credential and region resolution (not any provider \"aws\" block), and needs kms:GetPublicKey and kms:Sign permissions. Set AWS_REGION if your environment doesn't already provide one; a full key ARN's region is not used to route the call. ECC_NIST_P384 keys require buildkite-agent 4.15.0 or later; Terraform signs with an ECC_NIST_P384 key regardless of agent version, but an older agent rejects the key at startup.",
				MarkdownDescription: heredoc.Docf(
					`
						The ID, ARN, or alias of an AWS KMS key with %s usage. The provider
						signs with %s for %s keys and %s for %s keys. Terraform uses the AWS
						SDK's default credentials and region, and needs the %s and %s
						permissions. The signed step's JWS %s is set to the key's resolved ARN;
						this has no effect on verification by %s's own KMS verifier, but
						matters if you export this key's public half into a JWKS for
						verification elsewhere, since JWKS-based verifiers match keys by %s.

						~> **Agent Version Notice** %s keys require %s or later. Terraform
						signs with an %s key regardless of the verifying agent's version, but
						an older agent rejects the key at startup rather than failing
						verification, so upgrade agents before switching a verified pipeline
						to this key type.

						~> **Region Notice** This attribute resolves credentials and region
						using the AWS SDK's own chain (environment variables, shared
						config/credentials files, SSO, IMDS, and so on), exactly as the %s CLI
						would. It does not inherit region or credentials from a %s block
						elsewhere in your configuration, since Terraform providers don't share
						configuration with each other. A full key ARN's embedded region is
						also not used to route the API call; if the region resolved this way
						doesn't match the key's actual region, you'll get a missing-region
						error, or a %s even though the ARN is valid. Set %s (or an AWS
						profile) explicitly if you need a specific region.

						~> **Drift Notice** Both key types use ECDSA. ECDSA signatures are
						nondeterministic: every %s or %s that
						reads this data source produces a different, equally valid signature,
						so %s always shows as changed, and pays for a fresh %s call per command
						step on every read. There is no deterministic option when signing with
						AWS KMS. Using %s on a resource's %s also ignores intentional
						step changes and does not stop KMS calls.
					`,
					"`SIGN_VERIFY`",
					"`ES256`",
					"`ECC_NIST_P256`",
					"`ES384`",
					"`ECC_NIST_P384`",
					"`kms:GetPublicKey`",
					"`kms:Sign`",
					"`kid`",
					"`buildkite-agent`",
					"`kid`",
					"`ECC_NIST_P384`",
					"`buildkite-agent 4.15.0`",
					"`ECC_NIST_P384`",
					"`aws`",
					"`provider \"aws\" {}`",
					"`NotFoundException`",
					"`AWS_REGION`",
					"`terraform plan`",
					"`terraform apply`",
					"`steps`",
					"`kms:Sign`",
					"`ignore_changes`",
					"`steps`",
				),
				Optional:   true,
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"gcp_kms_key": schema.StringAttribute{
				Description: "The full Google Cloud KMS signing key version name (projects/PROJECT/locations/LOCATION/keyRings/RING/cryptoKeys/KEY/cryptoKeyVersions/VERSION). Terraform uses Application Default Credentials and needs cloudkms.cryptoKeyVersions.viewPublicKey and cloudkms.cryptoKeyVersions.useToSign permissions. Requires buildkite-agent 3.121.0 or later. Agents 3.121.0-3.135.0 always verify GCP KMS signatures as ES256 regardless of the key's algorithm, so use an EC_SIGN_P256_SHA256 key unless every verifying agent is 3.136.0 or later. Signs once per command step (not once per pipeline), so HSM key quotas can be exceeded under load; 429 RESOURCE_EXHAUSTED responses are retried with backoff.",
				MarkdownDescription: heredoc.Docf(
					`
						The full Google Cloud KMS signing key version name
						(%s). Terraform uses Application Default Credentials, and needs the
						%s and %s permissions.

						The signed step's JWS %s is set to this key version name, for the
						same reason it matters for AWS KMS: no effect on %s's own KMS
						verifier, but it's what a JWKS-based verifier elsewhere would match
						against.

						~> **Agent Version Notice** Google Cloud KMS support requires
						Buildkite agent %s or later. Agent versions %s to %s always verify
						Google Cloud KMS signatures as %s, regardless of the key version's
						actual algorithm. If any agent that verifies these steps is older
						than %s, use an %s key; other key algorithms will fail verification
						on those agent versions, and be blocked unless %s is set to %s.

						As with AWS KMS, the ECDSA and RSA-PSS algorithms this attribute
						supports (%s, %s, %s, %s) are nondeterministic, so %s will change on
						every read. Unlike AWS
						KMS, Google Cloud KMS also supports RSA-PKCS1v1.5 keys (%s,
						%s, %s, or
						%s, signing as %s/%s), which are deterministic and avoid
						this drift. Note that %s and %s keys do not support %s/%s, so this
						is only available through Google Cloud KMS.

						~> **Call Volume Notice** This attribute fetches the public key once
						per read, but signs once per command step in %s, not once for the
						whole pipeline. Call volume therefore scales with step count,
						multiplied again by however many %s reads Terraform evaluates in
						parallel. HSM-backed keys in particular have low per-key quotas, so
						it's easy to trigger %s (HTTP %s) under load. This provider retries
						%s responses with backoff, but a sustained quota breach will still
						fail the read; request a quota increase, use a software-backed key,
						or lower Terraform's %s if this happens routinely.
					`,
					"`projects/PROJECT/locations/LOCATION/keyRings/RING/cryptoKeys/KEY/cryptoKeyVersions/VERSION`",
					"`cloudkms.cryptoKeyVersions.viewPublicKey`",
					"`cloudkms.cryptoKeyVersions.useToSign`",
					"`kid`",
					"`buildkite-agent`",
					"`3.121.0`",
					"`3.121.0`",
					"`3.135.0`",
					"`ES256`",
					"`3.136.0`",
					"`EC_SIGN_P256_SHA256`",
					"`verification-failure-behavior`",
					"`warn`",
					"`ES256`",
					"`ES384`",
					"`PS256`",
					"`PS512`",
					"`steps`",
					"`RSA_SIGN_PKCS1_2048_SHA256`",
					"`RSA_SIGN_PKCS1_3072_SHA256`",
					"`RSA_SIGN_PKCS1_4096_SHA256`",
					"`RSA_SIGN_PKCS1_4096_SHA512`",
					"`RS256`",
					"`RS512`",
					"`jwks`",
					"`jwks_file`",
					"`RS256`",
					"`RS512`",
					"`unsigned_steps`",
					"`buildkite_signed_pipeline_steps`",
					"`RESOURCE_EXHAUSTED`",
					"`429`",
					"`429`",
					"`-parallelism`",
				),
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					stringvalidator.RegexMatches(
						gcpKMSKeyVersionNamePattern,
						"must be a full key version resource name: projects/PROJECT/locations/LOCATION/keyRings/RING/cryptoKeys/KEY/cryptoKeyVersions/VERSION",
					),
				},
			},
			"jwks_file": schema.StringAttribute{
				Description: "The path to a local file containing the JWKS to use for signing. If `jwks_key_id` is not specified, and the set contains exactly one key, that key will be used.",
				MarkdownDescription: heredoc.Docf(
					`
						The path to a file containing the JSON Web Key Set (JWKS) to use for
						signing. Users will have to ensure that the JWKS file is present on systems
						running Terraform. If %s is not specified, and the set contains exactly one
						key, that key will be used.

						~> **Security Notice** The secret key referenced in the %s attribute is
						expected to be stored *unencrypted* as a file on the system running
						Terraform. You are responsible for securing it on this system while
						Terraform is running, and cleaning it up after it has finished running.
					`,
					"`jwks_key_id`",
					"`jwks_file`",
				),
				Optional: true,
				Validators: []validator.String{
					stringvalidator.ExactlyOneOf(path.MatchRoot("jwks"), path.MatchRoot("jwks_file"), path.MatchRoot("aws_kms_key"), path.MatchRoot("gcp_kms_key")),
					stringvalidator.LengthAtLeast(1),
				},
			},
			"jwks": schema.StringAttribute{
				Description: "The JSON Web Key Set (JWKS) to use for signing. All double-quotes in the JSON object must be escaped `\\\"`. If the `jwks_key_id` is not specified, and the set contains exactly one key, that key will be used.",
				MarkdownDescription: heredoc.Docf(
					`
						The JSON Web Key Set (JWKS) to use for signing.
						All double-quotes in the JSON object must be escaped %s.
						If %s is not specified, and the set contains exactly one key, that key will
						be used.

						~> **Security Notice** The secret key in the %s attribute will be stored
						*unencrypted* in your Terraform state file. This attribute is designed for
						users that have systems to to securely manage their state files. If you wish
						to avoid this, use the %s attribute instead.
					`,
					"`\\\"`",
					"`jwks_key_id`",
					"`jwks`",
					"`jwks_file`",
				),
				Optional:  true,
				Sensitive: true,
				Validators: []validator.String{
					&datasourcevalidator.JWKSValidator{},
				},
			},
			"jwks_key_id": schema.StringAttribute{
				Description: "The ID of the key in the JSON Web Key Set (JWKS) to use for signing. If this is not specified, and the JWKS contains exactly one key, that key will be used.",
				MarkdownDescription: heredoc.Doc(
					`
						The ID of the key in the JSON Web Key Set (JWKS) to use for signing.
						If this is not specified, and the key set contains exactly one key, that key
						will be used. Do not set this when signing with KMS.
					`,
				),
				Optional: true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot("aws_kms_key"), path.MatchRoot("gcp_kms_key")),
				},
			},
			"steps": schema.StringAttribute{
				Description: "The signed steps in YAML format.",
				Computed:    true,
			},
		},
	}
}

func (s *signedPipelineStepsDataSource) Read(
	ctx context.Context,
	req datasource.ReadRequest,
	resp *datasource.ReadResponse,
) {
	var data signedPipelineStepsDatasourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The schema's ExactlyOneOf/ConflictsWith validators skip validation entirely
	// when one of these attributes is unknown at plan time (for example, a
	// reference to a resource that hasn't been created yet), so an invalid
	// combination can reach Read, once every value has resolved, uncaught. Guard
	// against that here, since the switch below would otherwise silently prefer
	// AWS KMS over GCP KMS over JWKS rather than erroring.
	signingSources := 0
	for _, set := range []bool{!data.JWKS.IsNull(), !data.JWKSFile.IsNull(), !data.AWSKMSKey.IsNull(), !data.GCPKMSKey.IsNull()} {
		if set {
			signingSources++
		}
	}
	if signingSources != 1 {
		resp.Diagnostics.AddError(
			"Invalid signing key configuration",
			fmt.Sprintf("Exactly one of `jwks`, `jwks_file`, `aws_kms_key`, or `gcp_kms_key` must be set, but %d were.", signingSources),
		)
		return
	}

	unsignedSteps := data.UnsignedSteps.ValueString()
	expansions, err := interpolate.Identifiers(unsignedSteps)
	if err != nil {
		resp.Diagnostics.AddError("Failed to discover environment expansions in unsigned steps", err.Error())
		return
	}

	if len(expansions) > 0 {
		for i, e := range expansions {
			// in interpolate, the identifiers of expansions don't have the $ prefix, and escaped expansions only have one
			expansions[i] = "$" + e
		}

		err = fmt.Errorf("pipeline contains environment interpolations, which are only supported when dynamically "+
			"uploading a pipeline, and not when statically signing pipelines using this tool. "+
			"Note that terraform interpolations (eg `${var.some_variable}`) are fully supported, but environment interpolations "+
			"(eg `$SOME_VARIABLE`) are not. "+
			"Please remove the following interpolation directives from the `unsigned_steps` input: %s", strings.Join(expansions, ", "))
		resp.Diagnostics.AddError("Environment interpolations are not allowed", err.Error())
		return
	}

	p, err := pipeline.Parse(strings.NewReader(unsignedSteps))
	if err != nil {
		resp.Diagnostics.AddError("Unable to parse pipeline steps", err.Error())
		return
	}

	requestCtx := ctx
	if !data.AWSKMSKey.IsNull() || !data.GCPKMSKey.IsNull() {
		timeout, diags := s.client.readTimeout(ctx)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
		var cancel context.CancelFunc
		requestCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var key signature.Key
	switch {
	case !data.AWSKMSKey.IsNull():
		key, err = newAWSKMSSigningKey(requestCtx, data.AWSKMSKey.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Unable to use AWS KMS signing key", err.Error())
			return
		}
	case !data.GCPKMSKey.IsNull():
		client, err := gcpKMS.NewKeyManagementRESTClient(requestCtx, s.gcpKMSOptions...)
		if err != nil {
			resp.Diagnostics.AddError("Unable to create Google Cloud KMS client", err.Error())
			return
		}
		defer client.Close()
		key, err = newGCPKMSSigningKey(requestCtx, client, data.GCPKMSKey.ValueString())
		if err != nil {
			resp.Diagnostics.AddError("Unable to use Google Cloud KMS signing key", err.Error())
			return
		}
	default:
		jwksKey := data.jwksSigningKey(&resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}

		// The agent doesn't sign pipelines with ML-DSA (AKP) keys yet. Their
		// signatures are too large for Buildkite to store well. Match the agent
		// until it supports them. See https://github.com/buildkite/agent/pull/4791
		if jwksKey.KeyType() == jwa.AKP() {
			alg, _ := jwksKey.Algorithm()
			resp.Diagnostics.AddError(
				"Unsupported signing key",
				fmt.Sprintf("signing pipelines with %s keys isn't supported yet", alg),
			)
			return
		}
		key = jwksKey
	}

	// SignSteps only sees command steps, so apply pipeline-level checkout first.
	// https://github.com/buildkite/go-pipeline/pull/73, first released in v0.18.0, made checkout part of the signed
	// fields. Verification rejects checkout added during dispatch if it wasn't
	// present during signing.
	mergePipelineCheckout(p.Steps, p.Checkout)
	if err := signature.SignSteps(requestCtx, p.Steps, key, data.Repository.ValueString(), signature.WithEnv(p.Env.ToMap())); err != nil {
		resp.Diagnostics.AddError("Failed to sign pipeline", err.Error())
		return
	}

	signedSteps, err := yaml.Marshal(p)
	if err != nil {
		resp.Diagnostics.AddError("Failed to marshal pipeline", err.Error())
		return
	}

	data.Steps = types.StringValue(string(signedSteps))
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (data *signedPipelineStepsDatasourceModel) jwksSigningKey(diags *diag.Diagnostics) jwk.Key {
	jwksContents := []byte(data.JWKS.ValueString())
	if data.JWKS.IsNull() {
		var err error
		jwksContents, err = os.ReadFile(data.JWKSFile.ValueString())
		if err != nil {
			diags.AddError("Unable to read JWKS file", err.Error())
			return nil
		}
	}

	// Reject the whole JWKS if any key fails to parse.
	jwks, err := jwk.Parse(jwksContents, jwk.WithStrictKeySetParsing(true))
	if err != nil {
		diags.AddError("Unable to parse JWKS", err.Error())
		return nil
	}

	if data.JWKSKeyID.IsNull() {
		if jwks.Len() != 1 {
			diags.AddError(
				"Cannot find key",
				"JWKS does not contain exactly one key, but no key ID was specified",
			)
			return nil
		}
		key, _ := jwks.Key(0)
		return key
	}

	keyID := data.JWKSKeyID.ValueString()
	key, ok := jwks.LookupKeyID(keyID)
	if !ok {
		diags.AddError("Cannot find key", fmt.Sprintf("The key with ID %q was not found in the JWKS", keyID))
	}
	return key
}

// kmsSigningKey lets go-pipeline build the same detached JWS for both cloud backends.
type kmsSigningKey struct {
	publicKey crypto.PublicKey
	keyID     string
	algorithm jwa.SignatureAlgorithm
	sign      func([]byte, crypto.SignerOpts) ([]byte, error)
}

func (k *kmsSigningKey) Public() crypto.PublicKey            { return k.publicKey }
func (k *kmsSigningKey) KeyID() string                       { return k.keyID }
func (k *kmsSigningKey) Algorithm() (jwa.KeyAlgorithm, bool) { return k.algorithm, true }
func (k *kmsSigningKey) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	return k.sign(digest, opts)
}

func newAWSKMSSigningKey(ctx context.Context, keyRef string) (*kmsSigningKey, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading AWS SDK configuration: %w", err)
	}
	client := awsKMS.NewFromConfig(cfg)
	key, err := client.GetPublicKey(ctx, &awsKMS.GetPublicKeyInput{KeyId: aws.String(keyRef)})
	if err != nil {
		return nil, fmt.Errorf("getting public key for %q: %w", keyRef, err)
	}
	if key.KeyUsage != awsKMSTypes.KeyUsageTypeSignVerify {
		return nil, fmt.Errorf("key %q must have SIGN_VERIFY usage, got %s", keyRef, key.KeyUsage)
	}
	var jwsAlg jwa.SignatureAlgorithm
	var kmsAlg awsKMSTypes.SigningAlgorithmSpec
	switch key.KeySpec {
	case awsKMSTypes.KeySpecEccNistP256:
		jwsAlg, kmsAlg = jwa.ES256(), awsKMSTypes.SigningAlgorithmSpecEcdsaSha256
	case awsKMSTypes.KeySpecEccNistP384:
		jwsAlg, kmsAlg = jwa.ES384(), awsKMSTypes.SigningAlgorithmSpecEcdsaSha384
	default:
		return nil, fmt.Errorf("key %q must be ECC_NIST_P256 or ECC_NIST_P384, got %s", keyRef, key.KeySpec)
	}
	publicKey, err := x509.ParsePKIXPublicKey(key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("parsing AWS KMS public key: %w", err)
	}
	keyARN := aws.ToString(key.KeyId)
	if keyARN == "" {
		return nil, fmt.Errorf("AWS KMS returned no key ARN for %q", keyRef)
	}

	return &kmsSigningKey{
		publicKey: publicKey,
		keyID:     keyARN,
		algorithm: jwsAlg,
		sign: func(digest []byte, _ crypto.SignerOpts) ([]byte, error) {
			result, err := client.Sign(ctx, &awsKMS.SignInput{
				KeyId:            aws.String(keyRef),
				Message:          digest,
				MessageType:      awsKMSTypes.MessageTypeDigest,
				SigningAlgorithm: kmsAlg,
			})
			if err != nil {
				return nil, fmt.Errorf("signing with AWS KMS: %w", err)
			}
			// Keep the original reference for alias-based IAM policies, but bind the JWS to the resolved key.
			if signedWith := aws.ToString(result.KeyId); signedWith != keyARN {
				return nil, fmt.Errorf("AWS KMS signed with %q, expected %q for %q", signedWith, keyARN, keyRef)
			}
			return result.Signature, nil
		},
	}, nil
}

// gcpKMSKeyVersionNamePattern matches a full Cloud KMS key version resource name,
// catching malformed input (a missing /cryptoKeyVersions/N, trailing whitespace
// from a file() call, and so on) before it reaches the API as an opaque REST error.
var gcpKMSKeyVersionNamePattern = regexp.MustCompile(`^projects/[^/]+/locations/[^/]+/keyRings/[^/]+/cryptoKeys/[^/]+/cryptoKeyVersions/[0-9]+$`)

// gcpKMSRetryOn429 extends the GCP KMS client's default REST retry policy (which only
// retries 503/504) to also retry 429 RESOURCE_EXHAUSTED, since HSM-backed keys in
// particular have low QPS quotas that signing a multi-step pipeline can exceed. The
// backoff parameters match the client library's own defaults for these RPCs.
var gcpKMSRetryOn429 = gax.WithRetry(func() gax.Retryer {
	return gax.OnHTTPCodes(gax.Backoff{
		Initial:    100 * time.Millisecond,
		Max:        60000 * time.Millisecond,
		Multiplier: 1.30,
	},
		http.StatusTooManyRequests,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
	)
})

func newGCPKMSSigningKey(ctx context.Context, client *gcpKMS.KeyManagementClient, keyName string) (*kmsSigningKey, error) {
	crcTable := crc32.MakeTable(crc32.Castagnoli)

	key, err := client.GetPublicKey(ctx, &kmspb.GetPublicKeyRequest{Name: keyName}, gcpKMSRetryOn429)
	if err != nil {
		return nil, fmt.Errorf("getting public key for %q: %w", keyName, err)
	}
	if key.PemCrc32C != nil && key.PemCrc32C.Value != int64(crc32.Checksum([]byte(key.Pem), crcTable)) {
		return nil, fmt.Errorf("public key response from Google Cloud KMS failed CRC32C verification")
	}
	var alg jwa.SignatureAlgorithm
	switch key.Algorithm {
	case kmspb.CryptoKeyVersion_EC_SIGN_P256_SHA256:
		alg = jwa.ES256()
	case kmspb.CryptoKeyVersion_EC_SIGN_P384_SHA384:
		alg = jwa.ES384()
	case kmspb.CryptoKeyVersion_RSA_SIGN_PKCS1_2048_SHA256,
		kmspb.CryptoKeyVersion_RSA_SIGN_PKCS1_3072_SHA256,
		kmspb.CryptoKeyVersion_RSA_SIGN_PKCS1_4096_SHA256:
		alg = jwa.RS256()
	case kmspb.CryptoKeyVersion_RSA_SIGN_PSS_2048_SHA256,
		kmspb.CryptoKeyVersion_RSA_SIGN_PSS_3072_SHA256,
		kmspb.CryptoKeyVersion_RSA_SIGN_PSS_4096_SHA256:
		alg = jwa.PS256()
	case kmspb.CryptoKeyVersion_RSA_SIGN_PKCS1_4096_SHA512:
		alg = jwa.RS512()
	case kmspb.CryptoKeyVersion_RSA_SIGN_PSS_4096_SHA512:
		alg = jwa.PS512()
	default:
		return nil, fmt.Errorf("unsupported Google Cloud KMS signing algorithm: %s", key.Algorithm)
	}
	block, _ := pem.Decode([]byte(key.Pem))
	if block == nil {
		return nil, fmt.Errorf("decoding Google Cloud KMS public key PEM")
	}
	publicKey, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing Google Cloud KMS public key: %w", err)
	}

	return &kmsSigningKey{
		publicKey: publicKey,
		keyID:     keyName,
		algorithm: alg,
		sign: func(digest []byte, opts crypto.SignerOpts) ([]byte, error) {
			req := &kmspb.AsymmetricSignRequest{
				Name:         keyName,
				Digest:       &kmspb.Digest{},
				DigestCrc32C: wrapperspb.Int64(int64(crc32.Checksum(digest, crcTable))),
			}
			switch opts.HashFunc() {
			case crypto.SHA256:
				req.Digest.Digest = &kmspb.Digest_Sha256{Sha256: digest}
			case crypto.SHA384:
				req.Digest.Digest = &kmspb.Digest_Sha384{Sha384: digest}
			case crypto.SHA512:
				req.Digest.Digest = &kmspb.Digest_Sha512{Sha512: digest}
			default:
				return nil, fmt.Errorf("unsupported Google Cloud KMS digest: %v", opts.HashFunc())
			}
			result, err := client.AsymmetricSign(ctx, req, gcpKMSRetryOn429)
			if err != nil {
				return nil, fmt.Errorf("signing with Google Cloud KMS: %w", err)
			}
			if result.Name != keyName {
				return nil, fmt.Errorf("unexpected signing key: Google Cloud KMS signed with %q, expected %q", result.Name, keyName)
			}
			if !result.VerifiedDigestCrc32C || result.SignatureCrc32C == nil ||
				result.SignatureCrc32C.Value != int64(crc32.Checksum(result.Signature, crcTable)) {
				return nil, fmt.Errorf("signing response from Google Cloud KMS failed CRC32C verification")
			}
			return result.Signature, nil
		},
	}, nil
}

func mergePipelineCheckout(steps pipeline.Steps, checkout *pipeline.Checkout) {
	if checkout == nil {
		return
	}

	for _, step := range steps {
		switch step := step.(type) {
		case *pipeline.CommandStep:
			step.MergeCheckoutFromPipeline(checkout)
		case *pipeline.GroupStep:
			mergePipelineCheckout(step.Steps, checkout)
		}
	}
}
