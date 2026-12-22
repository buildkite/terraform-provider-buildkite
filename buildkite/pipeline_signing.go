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
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	awsKMS "github.com/aws/aws-sdk-go-v2/service/kms"
	awsKMSTypes "github.com/aws/aws-sdk-go-v2/service/kms/types"
	"github.com/buildkite/go-pipeline"
	"github.com/buildkite/go-pipeline/signature"
	"github.com/buildkite/interpolate"
	gax "github.com/googleapis/gax-go/v2"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"google.golang.org/api/option"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"gopkg.in/yaml.v3"
)

// pipelineSigningConfig holds the inputs that the signed_pipeline_steps data source and resource share.
// Exactly one of JWKS, JWKSFile, AWSKMSKey, or GCPKMSKey must be non-null.
type pipelineSigningConfig struct {
	UnsignedSteps string
	Repository    string
	JWKS          types.String
	JWKSFile      types.String
	JWKSKeyID     types.String
	AWSKMSKey     types.String
	GCPKMSKey     types.String
}

// parseUnsignedPipeline checks the unsigned steps without touching any key, so callers can run it during plan.
func parseUnsignedPipeline(unsignedSteps string, diags *diag.Diagnostics) *pipeline.Pipeline {
	expansions, err := interpolate.Identifiers(unsignedSteps)
	if err != nil {
		diags.AddError("Failed to discover environment expansions in unsigned steps", err.Error())
		return nil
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
		diags.AddError("Environment interpolations are not allowed", err.Error())
		return nil
	}

	p, err := pipeline.Parse(strings.NewReader(unsignedSteps))
	if err != nil {
		diags.AddError("Unable to parse pipeline steps", err.Error())
		return nil
	}
	return p
}

// signPipelineSteps signs every command step and returns the signed pipeline YAML. kmsTimeout bounds
// the KMS calls; gcpKMSOptions is nil outside tests.
func signPipelineSteps(
	ctx context.Context,
	cfg pipelineSigningConfig,
	kmsTimeout func(context.Context) (time.Duration, diag.Diagnostics),
	gcpKMSOptions []option.ClientOption,
	diags *diag.Diagnostics,
) string {
	// The schema's ExactlyOneOf/ConflictsWith validators skip validation entirely
	// when one of these attributes is unknown at plan time (for example, a
	// reference to a resource that hasn't been created yet), so an invalid
	// combination can reach signing, once every value has resolved, uncaught. Guard
	// against that here, since the switch below would otherwise silently prefer
	// AWS KMS over GCP KMS over JWKS rather than erroring.
	signingSources := 0
	for _, set := range []bool{!cfg.JWKS.IsNull(), !cfg.JWKSFile.IsNull(), !cfg.AWSKMSKey.IsNull(), !cfg.GCPKMSKey.IsNull()} {
		if set {
			signingSources++
		}
	}
	if signingSources != 1 {
		diags.AddError(
			"Invalid signing key configuration",
			fmt.Sprintf("Exactly one of `jwks`, `jwks_file`, `aws_kms_key`, or `gcp_kms_key` must be set, but %d were.", signingSources),
		)
		return ""
	}

	p := parseUnsignedPipeline(cfg.UnsignedSteps, diags)
	if diags.HasError() {
		return ""
	}

	requestCtx := ctx
	if !cfg.AWSKMSKey.IsNull() || !cfg.GCPKMSKey.IsNull() {
		timeout, timeoutDiags := kmsTimeout(ctx)
		diags.Append(timeoutDiags...)
		if diags.HasError() {
			return ""
		}
		var cancel context.CancelFunc
		requestCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var key signature.Key
	var err error
	switch {
	case !cfg.AWSKMSKey.IsNull():
		key, err = newAWSKMSSigningKey(requestCtx, cfg.AWSKMSKey.ValueString())
		if err != nil {
			diags.AddError("Unable to use AWS KMS signing key", err.Error())
			return ""
		}
	case !cfg.GCPKMSKey.IsNull():
		client, err := gcpKMS.NewKeyManagementRESTClient(requestCtx, gcpKMSOptions...)
		if err != nil {
			diags.AddError("Unable to create Google Cloud KMS client", err.Error())
			return ""
		}
		defer client.Close()
		key, err = newGCPKMSSigningKey(requestCtx, client, cfg.GCPKMSKey.ValueString())
		if err != nil {
			diags.AddError("Unable to use Google Cloud KMS signing key", err.Error())
			return ""
		}
	default:
		jwksKey := cfg.jwksSigningKey(diags)
		if diags.HasError() {
			return ""
		}

		// The agent doesn't sign pipelines with ML-DSA (AKP) keys yet. Their
		// signatures are too large for Buildkite to store well. Match the agent
		// until it supports them. See https://github.com/buildkite/agent/pull/4791
		if jwksKey.KeyType() == jwa.AKP() {
			alg, _ := jwksKey.Algorithm()
			diags.AddError(
				"Unsupported signing key",
				fmt.Sprintf("signing pipelines with %s keys isn't supported yet", alg),
			)
			return ""
		}
		key = jwksKey
	}

	// SignSteps only sees command steps, so apply pipeline-level checkout first.
	// https://github.com/buildkite/go-pipeline/pull/73, first released in v0.18.0, made checkout part of the signed
	// fields. Verification rejects checkout added during dispatch if it wasn't
	// present during signing.
	mergePipelineCheckout(p.Steps, p.Checkout)
	if err := signature.SignSteps(requestCtx, p.Steps, key, cfg.Repository, signature.WithEnv(p.Env.ToMap())); err != nil {
		diags.AddError("Failed to sign pipeline", err.Error())
		return ""
	}

	signedSteps, err := yaml.Marshal(p)
	if err != nil {
		diags.AddError("Failed to marshal pipeline", err.Error())
		return ""
	}
	return string(signedSteps)
}

func (data pipelineSigningConfig) jwksSigningKey(diags *diag.Diagnostics) jwk.Key {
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
