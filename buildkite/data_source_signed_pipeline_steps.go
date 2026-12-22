package buildkite

import (
	"context"

	"github.com/MakeNowJust/heredoc"
	"github.com/buildkite/terraform-provider-buildkite/internal/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"google.golang.org/api/option"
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
				To sign only during apply and keep the signature until the inputs change, use the
				%s resource instead.

				ML-DSA keys aren't supported for signing yet. The Buildkite agent doesn't sign
				with them either.
			`,
			"`jwks`", "`jwks_file`", "`aws_kms_key`", "`gcp_kms_key`",
			"`buildkite_pipeline`",
			"[`buildkite_signed_pipeline_steps`](/docs/resources/signed_pipeline_steps)",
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

	signingConfig := pipelineSigningConfig{
		UnsignedSteps: data.UnsignedSteps.ValueString(),
		Repository:    data.Repository.ValueString(),
		JWKS:          data.JWKS,
		JWKSFile:      data.JWKSFile,
		JWKSKeyID:     data.JWKSKeyID,
		AWSKMSKey:     data.AWSKMSKey,
		GCPKMSKey:     data.GCPKMSKey,
	}
	signedSteps := signPipelineSteps(ctx, signingConfig, s.client.readTimeout, s.gcpKMSOptions, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	data.Steps = types.StringValue(signedSteps)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
