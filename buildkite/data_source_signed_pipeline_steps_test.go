package buildkite

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/MakeNowJust/heredoc"
	"github.com/buildkite/go-pipeline"
	"github.com/buildkite/go-pipeline/jwkutil"
	"github.com/buildkite/go-pipeline/signature"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"google.golang.org/api/option"
	"gopkg.in/yaml.v3"
)

func TestMergePipelineCheckout_NestedGroup(t *testing.T) {
	skip := true
	nested := &pipeline.CommandStep{}
	steps := pipeline.Steps{
		&pipeline.GroupStep{
			Steps: pipeline.Steps{nested},
		},
	}

	mergePipelineCheckout(steps, &pipeline.Checkout{Skip: &skip})

	if nested.Checkout == nil ||
		nested.Checkout.Skip == nil ||
		!*nested.Checkout.Skip {
		t.Errorf("checkout = %#v, want skip: true", nested.Checkout)
	}
}

const signedStepsOfflineProvider = `
provider "buildkite" {
    organization = "test-org"
    api_token    = "test-token"
    graphql_url  = "http://127.0.0.1:1/graphql"
    rest_url     = "http://127.0.0.1:1/v2"
    max_retries  = 0
}
`

func TestBuildkiteSignedPipelineStepsDataSource(t *testing.T) {
	const offlineProvider = signedStepsOfflineProvider
	const (
		repository = "my-repo"
		jwksKeyID  = "my-key-id"
	)

	steps := heredoc.Doc(`
		checkout:
		  skip: true
		steps:
		- label: ":pipeline:"
		  command: buildkite-agent pipeline upload
		  env:
		    LOCAL_ENV: "bar"
		env:
		  GLOBAL_ENV: "foo"
	`)

	privateJWKS, _, err := jwkutil.NewKeyPair(jwksKeyID, jwa.EdDSA())
	if err != nil {
		t.Fatalf("Failed to generate key pair: %v", err)
	}

	privateKey, ok := privateJWKS.Key(0)
	if !ok {
		t.Fatalf("Failed to get private key from JWKS")
	}

	jwks, err := json.Marshal(privateKey)
	if err != nil {
		t.Fatalf("Failed to marshal private key: %v", err)
	}

	p, err := pipeline.Parse(strings.NewReader(steps))
	if err != nil {
		t.Fatalf("Failed to parse pipeline: %v", err)
	}

	mergePipelineCheckout(p.Steps, p.Checkout)
	if err := signature.SignSteps(context.Background(), p.Steps, privateKey, repository, signature.WithEnv(p.Env.ToMap())); err != nil {
		t.Fatalf("Failed to sign pipeline: %v", err)
	}

	signedSteps, err := yaml.Marshal(p)
	if err != nil {
		t.Fatalf("Failed to marshal signed steps: %v", err)
	}

	t.Run("signed pipeline steps with a jwks attribute signs the steps", func(t *testing.T) {
		t.Parallel()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: offlineProvider + heredoc.Docf(
						`
							data "buildkite_signed_pipeline_steps" "my_signed_steps" {
							  repository     = %q
							  jwks           = %q
							  jwks_key_id    = %q
							  unsigned_steps = %q
							}
						`,
						repository,
						jwks,
						jwksKeyID,
						steps,
					),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr(
							"data.buildkite_signed_pipeline_steps.my_signed_steps",
							"steps",
							string(signedSteps),
						),
						resource.TestCheckResourceAttrWith(
							"data.buildkite_signed_pipeline_steps.my_signed_steps",
							"steps",
							func(got string) error {
								p, err := pipeline.Parse(strings.NewReader(got))
								if err != nil {
									return fmt.Errorf("parse signed steps: %w", err)
								}
								if len(p.Steps) != 1 {
									return fmt.Errorf("got %d steps, want 1", len(p.Steps))
								}

								step, ok := p.Steps[0].(*pipeline.CommandStep)
								if !ok {
									return fmt.Errorf("got %T, want *pipeline.CommandStep", p.Steps[0])
								}

								if step.Checkout == nil ||
									step.Checkout.Skip == nil ||
									!*step.Checkout.Skip {
									return fmt.Errorf(
										"checkout = %#v, want skip: true",
										step.Checkout,
									)
								}

								if step.Signature == nil ||
									!slices.Contains(step.Signature.SignedFields, "checkout") {
									return fmt.Errorf(
										"signature = %#v, want checkout in signed fields",
										step.Signature,
									)
								}
								return nil
							},
						),
					),
				},
			},
		})
	})

	t.Run("signed pipeline steps with interpolations fails validation", func(t *testing.T) {
		t.Parallel()

		pipelineWithInterpolations := heredoc.Doc(`
			steps:
			- label: ":pipeline:"
				command: 'echo "$INTERPOLATE and $$ESCAPED"'
		`)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: offlineProvider + heredoc.Docf(
						`
							data "buildkite_signed_pipeline_steps" "my_signed_steps" {
							  repository     = %q
							  jwks           = %q
							  jwks_key_id    = %q
							  unsigned_steps = %q
							}
						`,
						repository,
						jwks,
						jwksKeyID,
						pipelineWithInterpolations,
					),
					ExpectError: regexp.MustCompile(regexp.QuoteMeta("Environment interpolations are not allowed")),
				},
			},
		})
	})

	t.Run("signed pipeline steps with escaped interpolations regex", func(t *testing.T) {
		t.Parallel()

		pipelineWithEscapedInterpolations := heredoc.Doc(`
			steps:
			- label: ":pipeline:"
			  command: buildkite-agent pipeline upload
			  if: 'pipeline.slug !~ /^.+-main\z/'
		`)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: offlineProvider + heredoc.Docf(
						`
							data "buildkite_signed_pipeline_steps" "my_signed_steps" {
							  repository     = %q
							  jwks           = %q
							  jwks_key_id    = %q
							  unsigned_steps = %q
							}
						`,
						repository,
						jwks,
						jwksKeyID,
						pipelineWithEscapedInterpolations,
					),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttrSet(
							"data.buildkite_signed_pipeline_steps.my_signed_steps",
							"steps",
						),
					),
				},
			},
		})
	})

	t.Run("signed pipeline steps with a jwks file attribute signs the steps", func(t *testing.T) {
		t.Parallel()

		jwksFile := writeToTempFile(t, jwks)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: offlineProvider + heredoc.Docf(
						`
							data "buildkite_signed_pipeline_steps" "my_signed_steps" {
							  repository     = %q
							  jwks_file      = %q
							  jwks_key_id    = %q
							  unsigned_steps = %q
							}
						`,
						repository,
						jwksFile,
						jwksKeyID,
						steps,
					),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr(
							"data.buildkite_signed_pipeline_steps.my_signed_steps",
							"steps",
							string(signedSteps),
						),
					),
				},
			},
		})
	})

	for _, alg := range []jwa.SignatureAlgorithm{jwa.ES512(), jwa.PS512()} {
		t.Run(fmt.Sprintf("signed pipeline steps with %s keys sign verifiable steps", alg), func(t *testing.T) {
			t.Parallel()

			algPrivateJWKS, algPublicJWKS, err := jwkutil.NewKeyPair(jwksKeyID, alg)
			if err != nil {
				t.Fatalf("Failed to generate %s key pair: %v", alg, err)
			}

			algJWKS, err := json.Marshal(algPrivateJWKS)
			if err != nil {
				t.Fatalf("Failed to marshal %s JWKS: %v", alg, err)
			}

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{
						Config: offlineProvider + heredoc.Docf(
							`
								data "buildkite_signed_pipeline_steps" "my_signed_steps" {
								  repository     = %q
								  jwks           = %q
								  jwks_key_id    = %q
								  unsigned_steps = %q
								}
							`,
							repository,
							algJWKS,
							jwksKeyID,
							steps,
						),
						// ES512 and PS512 signatures are nondeterministic. Verify them with
						// the public key instead of comparing them to a fixed value.
						Check: resource.TestCheckResourceAttrWith(
							"data.buildkite_signed_pipeline_steps.my_signed_steps",
							"steps",
							func(got string) error {
								p, err := pipeline.Parse(strings.NewReader(got))
								if err != nil {
									return fmt.Errorf("parse signed steps: %w", err)
								}

								step, ok := p.Steps[0].(*pipeline.CommandStep)
								if !ok {
									return fmt.Errorf("got %T, want *pipeline.CommandStep", p.Steps[0])
								}

								return signature.VerifyStep(context.Background(), step, algPublicJWKS, repository, signature.WithEnv(p.Env.ToMap()))
							},
						),
					},
				},
			})
		})
	}

	// A second key so the JWKS holds more than one key.
	otherJWKS, _, err := jwkutil.NewKeyPair("other-key-id", jwa.EdDSA())
	if err != nil {
		t.Fatalf("Failed to generate second key pair: %v", err)
	}

	otherKey, ok := otherJWKS.Key(0)
	if !ok {
		t.Fatalf("Failed to get second private key from JWKS")
	}

	otherKeyJSON, err := json.Marshal(otherKey)
	if err != nil {
		t.Fatalf("Failed to marshal second private key: %v", err)
	}

	twoKeyJWKS := fmt.Sprintf(`{"keys":[%s,%s]}`, jwks, otherKeyJSON)

	for _, tc := range []struct {
		name        string
		jwksAttrs   string
		expectError string
	}{
		{
			name:        "a jwks_key_id that is not in the jwks",
			jwksAttrs:   fmt.Sprintf("jwks = %q\njwks_key_id = %q", jwks, "missing-key-id"),
			expectError: `The key with ID "missing-key-id" was not found in the JWKS`,
		},
		{
			name:        "a multi-key jwks and no jwks_key_id",
			jwksAttrs:   fmt.Sprintf("jwks = %q", twoKeyJWKS),
			expectError: "JWKS does not contain exactly one key, but no key ID was specified",
		},
		{
			name:        "a jwks_file that does not exist",
			jwksAttrs:   fmt.Sprintf("jwks_file = %q", "/nonexistent/jwks.json"),
			expectError: "Unable to read JWKS file",
		},
	} {
		t.Run(fmt.Sprintf("signed pipeline steps with %s fails", tc.name), func(t *testing.T) {
			t.Parallel()

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{
						Config: offlineProvider + heredoc.Docf(
							`
								data "buildkite_signed_pipeline_steps" "my_signed_steps" {
								  repository     = %q
								  unsigned_steps = %q
								  %s
								}
							`,
							repository,
							steps,
							tc.jwksAttrs,
						),
						ExpectError: regexp.MustCompile(regexp.QuoteMeta(tc.expectError)),
					},
				},
			})
		})
	}

	for _, tc := range []struct {
		alg    jwa.SignatureAlgorithm
		params mldsa.Parameters
	}{
		{jwa.MLDSA44(), mldsa.MLDSA44()},
		{jwa.MLDSA65(), mldsa.MLDSA65()},
		{jwa.MLDSA87(), mldsa.MLDSA87()},
	} {
		t.Run(fmt.Sprintf("signed pipeline steps with an %s key fails", tc.alg), func(t *testing.T) {
			t.Parallel()

			priv, err := mldsa.GenerateKey(tc.params)
			if err != nil {
				t.Fatalf("Failed to generate %s key: %v", tc.alg, err)
			}

			key, err := jwk.Import[jwk.Key](priv)
			if err != nil {
				t.Fatalf("Failed to import %s key: %v", tc.alg, err)
			}

			if err := key.Set(jwk.KeyIDKey, jwksKeyID); err != nil {
				t.Fatalf("Failed to set key ID: %v", err)
			}

			mldsaJWKS, err := json.Marshal(key)
			if err != nil {
				t.Fatalf("Failed to marshal %s key: %v", tc.alg, err)
			}

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{
						Config: offlineProvider + heredoc.Docf(
							`
								data "buildkite_signed_pipeline_steps" "my_signed_steps" {
								  repository     = %q
								  jwks           = %q
								  jwks_key_id    = %q
								  unsigned_steps = %q
								}
							`,
							repository,
							mldsaJWKS,
							jwksKeyID,
							steps,
						),
						ExpectError: regexp.MustCompile(regexp.QuoteMeta(
							fmt.Sprintf("signing pipelines with %s keys isn't supported yet", tc.alg),
						)),
					},
				},
			})
		})
	}

	jwksWithBadKey := fmt.Sprintf(`{"keys":[%s,{"kty":"bogus","kid":"bad-key"}]}`, jwks)
	jwksWithBadKeyFile := writeToTempFile(t, []byte(jwksWithBadKey))

	// The jwks attribute is checked by the validator. The jwks_file attribute
	// is only parsed when the data source is read.
	for _, tc := range []struct {
		name        string
		jwksAttr    string
		expectError string
	}{
		{"jwks", fmt.Sprintf("jwks = %q", jwksWithBadKey), "Please provide a valid JSON Web Key Set"},
		{"jwks_file", fmt.Sprintf("jwks_file = %q", jwksWithBadKeyFile), "Unable to parse JWKS"},
	} {
		t.Run(fmt.Sprintf("signed pipeline steps with an unparseable key in %s fails", tc.name), func(t *testing.T) {
			t.Parallel()

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{
						Config: offlineProvider + heredoc.Docf(
							`
								data "buildkite_signed_pipeline_steps" "my_signed_steps" {
								  repository     = %q
								  %s
								  jwks_key_id    = %q
								  unsigned_steps = %q
								}
							`,
							repository,
							tc.jwksAttr,
							jwksKeyID,
							steps,
						),
						ExpectError: regexp.MustCompile(regexp.QuoteMeta(tc.expectError)),
					},
				},
			})
		})
	}

	t.Run("signed pipeline steps with a jwks_file and a jwks fails validation", func(t *testing.T) {
		t.Parallel()

		jwksFile := writeToTempFile(t, jwks)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: offlineProvider + heredoc.Docf(
						`
							data "buildkite_signed_pipeline_steps" "my_signed_steps" {
							  repository     = %q
							  jwks           = %q
							  jwks_file      = %q
							  jwks_key_id    = %q
							  unsigned_steps = %q
							}
						`,
						repository,
						jwks,
						jwksFile,
						jwksKeyID,
						steps,
					),
					ExpectError: regexp.MustCompile(regexp.QuoteMeta("Error: Invalid Attribute Combination")),
				},
			},
		})
	})

	t.Run("signed pipeline steps without a jwks_file or a jwks fails validation", func(t *testing.T) {
		t.Parallel()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: offlineProvider + heredoc.Docf(
						`
							data "buildkite_signed_pipeline_steps" "my_signed_steps" {
							  repository     = %q
							  unsigned_steps = %q
							}
						`,
						repository,
						steps,
					),
					ExpectError: regexp.MustCompile(regexp.QuoteMeta("Error: Invalid Attribute Combination")),
				},
			},
		})
	})
}

// signedStepsTestProvider lets GCP KMS tests point the data source at a local
// mock server. The AWS KMS tests redirect via the AWS_ENDPOINT_URL_KMS
// environment variable instead, but the GCP client has no equivalent env var
// for its endpoint, so it must be set through an option.ClientOption passed at
// construction time — hence wrapping the provider to inject one.
type signedStepsTestProvider struct {
	*terraformProvider
	gcpOptions []option.ClientOption
}

func (p signedStepsTestProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		func() datasource.DataSource { return &signedPipelineStepsDataSource{gcpKMSOptions: p.gcpOptions} },
	}
}

func TestBuildkiteSignedPipelineStepsKMS(t *testing.T) {
	const repository = "git@github.com:example/pipeline.git"
	const steps = "checkout:\n  skip: true\nenv:\n  GREETING: hello\nsteps:\n- command: echo hello\n"
	// setAWSKMSTestEnv points the AWS SDK at the given mock endpoint and
	// isolates it from the developer's own environment: AWS_ACCESS_KEY_ID,
	// AWS_REGION, etc. take priority over a shared config/credentials file, but
	// other settings (a service-specific endpoint override, a custom retry mode)
	// could still leak in from ~/.aws if left unset.
	setAWSKMSTestEnv := func(t *testing.T, endpoint string) {
		t.Helper()
		t.Setenv("AWS_ACCESS_KEY_ID", "test-access-key")
		t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-key")
		t.Setenv("AWS_REGION", "us-east-1")
		t.Setenv("AWS_ENDPOINT_URL_KMS", endpoint)
		dir := t.TempDir()
		t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "no-credentials"))
		t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "no-config"))
		t.Setenv("AWS_PROFILE", "")
	}
	config := func(signingSource string) string {
		return signedStepsOfflineProvider + fmt.Sprintf(`
data "buildkite_signed_pipeline_steps" "kms" {
  repository     = %q
  unsigned_steps = %q
  %s
}
`, repository, steps, signingSource)
	}
	checkSignature := func(publicKey crypto.PublicKey, kid string, alg jwa.SignatureAlgorithm) resource.TestCheckFunc {
		return resource.TestCheckResourceAttrWith("data.buildkite_signed_pipeline_steps.kms", "steps", func(got string) error {
			p, err := pipeline.Parse(strings.NewReader(got))
			if err != nil {
				return err
			}
			if len(p.Steps) != 1 {
				return fmt.Errorf("got %d steps, want 1", len(p.Steps))
			}
			step, ok := p.Steps[0].(*pipeline.CommandStep)
			if !ok || step.Signature == nil || step.Signature.Algorithm != alg.String() {
				return fmt.Errorf("expected a command step signed with %s, got %#v", alg, p.Steps[0])
			}
			key, err := jwk.Import[jwk.Key](publicKey)
			if err != nil {
				return err
			}
			if err := key.Set(jwk.KeyIDKey, kid); err != nil {
				return err
			}
			if err := key.Set(jwk.AlgorithmKey, alg); err != nil {
				return err
			}
			keys := jwk.NewSet()
			if err := keys.AddKey(key); err != nil {
				return err
			}
			return signature.VerifyStep(t.Context(), step, keys, repository, signature.WithEnv(map[string]string{"GREETING": "hello"}))
		})
	}

	for _, tc := range []struct {
		keySpec    string
		curve      elliptic.Curve
		jwsAlg     jwa.SignatureAlgorithm
		kmsAlg     string
		digestSize int
	}{
		{"ECC_NIST_P256", elliptic.P256(), jwa.ES256(), "ECDSA_SHA_256", 32},
		{"ECC_NIST_P384", elliptic.P384(), jwa.ES384(), "ECDSA_SHA_384", 48},
	} {
		t.Run("AWS KMS resolves aliases and signs with "+tc.jwsAlg.String(), func(t *testing.T) {
			const alias = "alias/pipeline-signing"
			const arn = "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab"
			key, err := ecdsa.GenerateKey(tc.curve, rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-amz-json-1.1")
				var req struct {
					KeyId            string
					Message          []byte
					MessageType      string
					SigningAlgorithm string
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				switch r.Header.Get("X-Amz-Target") {
				case "TrentService.GetPublicKey":
					if req.KeyId != alias {
						http.Error(w, "expected the configured alias", http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"KeyId": arn, "KeySpec": tc.keySpec, "KeyUsage": "SIGN_VERIFY", "PublicKey": publicDER})
				case "TrentService.Sign":
					if req.KeyId != alias || req.MessageType != "DIGEST" || req.SigningAlgorithm != tc.kmsAlg || len(req.Message) != tc.digestSize {
						http.Error(w, "expected the configured alias and a digest for "+tc.kmsAlg, http.StatusBadRequest)
						return
					}
					sig, err := ecdsa.SignASN1(rand.Reader, key, req.Message)
					if err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"KeyId": arn, "Signature": sig, "SigningAlgorithm": tc.kmsAlg})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			setAWSKMSTestEnv(t, server.URL)

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{{
					Config: config(fmt.Sprintf("aws_kms_key = %q", alias)),
					Check:  checkSignature(&key.PublicKey, arn, tc.jwsAlg),
				}},
			})
		})
	}

	for _, tc := range []struct {
		keySpec, usage, wantError string
	}{
		{"RSA_2048", "SIGN_VERIFY", `must be ECC_NIST_P256 or\s+ECC_NIST_P384`},
		{"ECC_NIST_P384", "KEY_AGREEMENT", `must have SIGN_VERIFY\s+usage`},
	} {
		t.Run("AWS KMS rejects "+tc.keySpec+" with "+tc.usage, func(t *testing.T) {
			const alias = "alias/invalid-key"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-amz-json-1.1")
				switch r.Header.Get("X-Amz-Target") {
				case "TrentService.GetPublicKey":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"KeyId":     "arn:aws:kms:us-east-1:123456789012:key/invalid-key",
						"KeySpec":   tc.keySpec,
						"KeyUsage":  tc.usage,
						"PublicKey": []byte{},
					})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			setAWSKMSTestEnv(t, server.URL)

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{{
					Config:      config(fmt.Sprintf("aws_kms_key = %q", alias)),
					ExpectError: regexp.MustCompile(tc.wantError),
				}},
			})
		})
	}

	t.Run("AWS KMS rejects a signature from an unexpected key", func(t *testing.T) {
		const alias = "alias/pipeline-signing"
		const arn = "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab"
		const otherARN = "arn:aws:kms:us-east-1:123456789012:key/unexpected-key"
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-amz-json-1.1")
			var req struct {
				KeyId   string
				Message []byte
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			switch r.Header.Get("X-Amz-Target") {
			case "TrentService.GetPublicKey":
				_ = json.NewEncoder(w).Encode(map[string]any{"KeyId": arn, "KeySpec": "ECC_NIST_P256", "KeyUsage": "SIGN_VERIFY", "PublicKey": publicDER})
			case "TrentService.Sign":
				sig, err := ecdsa.SignASN1(rand.Reader, key, req.Message)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				// Respond as if a different key signed the digest than the one looked up.
				_ = json.NewEncoder(w).Encode(map[string]any{"KeyId": otherARN, "Signature": sig, "SigningAlgorithm": "ECDSA_SHA_256"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		setAWSKMSTestEnv(t, server.URL)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{{
				Config:      config(fmt.Sprintf("aws_kms_key = %q", alias)),
				ExpectError: regexp.MustCompile(`AWS KMS signed with`),
			}},
		})
	})

	t.Run("Google Cloud KMS uses the key version algorithm and checks integrity", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/2"
		const badChecksumKey = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/3"
		key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
		crcTable := crc32.MakeTable(crc32.Castagnoli)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey", "GET /v1/" + badChecksumKey + "/publicKey":
				_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": "EC_SIGN_P384_SHA384", "pem": string(publicPEM)})
			case "POST /v1/" + keyName + ":asymmetricSign", "POST /v1/" + badChecksumKey + ":asymmetricSign":
				var req struct {
					Digest       struct{ SHA384 []byte }
					DigestCRC32C int64 `json:",string"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				digest := req.Digest.SHA384
				if len(digest) != sha512.Size384 || req.DigestCRC32C != int64(crc32.Checksum(digest, crcTable)) {
					http.Error(w, "expected a SHA-384 digest with CRC32C", http.StatusBadRequest)
					return
				}
				sig, err := ecdsa.SignASN1(rand.Reader, key, digest)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				respondingKey := keyName
				if r.URL.Path == "/v1/"+badChecksumKey+":asymmetricSign" {
					respondingKey = badChecksumKey
				}
				checksum := crc32.Checksum(sig, crcTable)
				if r.URL.Path == "/v1/"+badChecksumKey+":asymmetricSign" {
					checksum ^= 1
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"name": respondingKey, "signature": sig, "signatureCrc32c": fmt.Sprint(checksum), "verifiedDigestCrc32c": true})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{
				{
					Config: config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
					Check:  checkSignature(&key.PublicKey, keyName, jwa.ES384()),
				},
				{
					Config:      config(fmt.Sprintf("gcp_kms_key = %q", badChecksumKey)),
					ExpectError: regexp.MustCompile(`failed\s+CRC32C\s+verification`),
				},
			},
		})
	})

	t.Run("Google Cloud KMS signs with each documented key algorithm", func(t *testing.T) {
		ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name      string
			algorithm string
			jwsAlg    jwa.SignatureAlgorithm
			digestLen int
			publicKey crypto.PublicKey
			sign      func(digest []byte) ([]byte, error)
		}{
			{
				name:      "EC_SIGN_P256_SHA256 signs with ES256",
				algorithm: "EC_SIGN_P256_SHA256",
				jwsAlg:    jwa.ES256(),
				digestLen: 32,
				publicKey: &ecKey.PublicKey,
				sign: func(digest []byte) ([]byte, error) {
					return ecdsa.SignASN1(rand.Reader, ecKey, digest)
				},
			},
			{
				name:      "RSA_SIGN_PKCS1_2048_SHA256 signs with RS256",
				algorithm: "RSA_SIGN_PKCS1_2048_SHA256",
				jwsAlg:    jwa.RS256(),
				digestLen: 32,
				publicKey: &rsaKey.PublicKey,
				sign: func(digest []byte) ([]byte, error) {
					return rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, digest)
				},
			},
			{
				name:      "RSA_SIGN_PSS_2048_SHA256 signs with PS256",
				algorithm: "RSA_SIGN_PSS_2048_SHA256",
				jwsAlg:    jwa.PS256(),
				digestLen: 32,
				publicKey: &rsaKey.PublicKey,
				sign: func(digest []byte) ([]byte, error) {
					return rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA256, digest, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA256})
				},
			},
			{
				name:      "RSA_SIGN_PKCS1_4096_SHA512 signs with RS512",
				algorithm: "RSA_SIGN_PKCS1_4096_SHA512",
				jwsAlg:    jwa.RS512(),
				digestLen: 64,
				publicKey: &rsaKey.PublicKey,
				sign: func(digest []byte) ([]byte, error) {
					return rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA512, digest)
				},
			},
			{
				name:      "RSA_SIGN_PSS_4096_SHA512 signs with PS512",
				algorithm: "RSA_SIGN_PSS_4096_SHA512",
				jwsAlg:    jwa.PS512(),
				digestLen: 64,
				publicKey: &rsaKey.PublicKey,
				sign: func(digest []byte) ([]byte, error) {
					return rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA512, digest, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: crypto.SHA512})
				},
			},
		}

		for i, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				keyName := fmt.Sprintf("projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/%d", 100+i)
				publicDER, err := x509.MarshalPKIXPublicKey(tc.publicKey)
				if err != nil {
					t.Fatal(err)
				}
				publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
				crcTable := crc32.MakeTable(crc32.Castagnoli)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "GET /v1/" + keyName + "/publicKey":
						_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": tc.algorithm, "pem": string(publicPEM)})
					case "POST /v1/" + keyName + ":asymmetricSign":
						var req struct {
							Digest struct {
								SHA256 []byte
								SHA512 []byte
							}
							DigestCRC32C int64 `json:",string"`
						}
						if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
							http.Error(w, err.Error(), http.StatusBadRequest)
							return
						}
						digest := req.Digest.SHA256
						if tc.digestLen == 64 {
							digest = req.Digest.SHA512
						}
						if len(digest) != tc.digestLen || req.DigestCRC32C != int64(crc32.Checksum(digest, crcTable)) {
							http.Error(w, "unexpected digest", http.StatusBadRequest)
							return
						}
						sig, err := tc.sign(digest)
						if err != nil {
							http.Error(w, err.Error(), http.StatusInternalServerError)
							return
						}
						_ = json.NewEncoder(w).Encode(map[string]any{
							"name":                 keyName,
							"signature":            sig,
							"signatureCrc32c":      fmt.Sprint(crc32.Checksum(sig, crcTable)),
							"verifiedDigestCrc32c": true,
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()

				resource.UnitTest(t, resource.TestCase{
					ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
						"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
							terraformProvider: &terraformProvider{version: "testing"},
							gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
						}),
					},
					Steps: []resource.TestStep{{
						Config: config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
						Check:  checkSignature(tc.publicKey, keyName, tc.jwsAlg),
					}},
				})
			})
		}
	})

	t.Run("Google Cloud KMS rejects a response that failed digest verification", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/10"
		key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
		crcTable := crc32.MakeTable(crc32.Castagnoli)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey":
				_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": "EC_SIGN_P384_SHA384", "pem": string(publicPEM)})
			case "POST /v1/" + keyName + ":asymmetricSign":
				var req struct {
					Digest       struct{ SHA384 []byte }
					DigestCRC32C int64 `json:",string"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				sig, err := ecdsa.SignASN1(rand.Reader, key, req.Digest.SHA384)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				// A correct signature and matching signature checksum, but GCP
				// reports that it did not verify the digest it received.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":                 keyName,
					"signature":            sig,
					"signatureCrc32c":      fmt.Sprint(crc32.Checksum(sig, crcTable)),
					"verifiedDigestCrc32c": false,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{{
				Config:      config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
				ExpectError: regexp.MustCompile(`failed\s+CRC32C\s+verification`),
			}},
		})
	})

	t.Run("Google Cloud KMS rejects a public key response that failed CRC32C verification", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/13"
		key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey":
				// A correct PEM, but a CRC32C that doesn't match it.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"algorithm": "EC_SIGN_P384_SHA384",
					"pem":       string(publicPEM),
					"pemCrc32c": "0",
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{{
				Config:      config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
				ExpectError: regexp.MustCompile(`public key response\s+from Google Cloud KMS\s+failed\s+CRC32C verification`),
			}},
		})
	})

	t.Run("Google Cloud KMS rejects a response signed with an unexpected key", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/14"
		const otherKeyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/15"
		key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
		crcTable := crc32.MakeTable(crc32.Castagnoli)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey":
				_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": "EC_SIGN_P384_SHA384", "pem": string(publicPEM)})
			case "POST /v1/" + keyName + ":asymmetricSign":
				var req struct {
					Digest struct{ SHA384 []byte }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				sig, err := ecdsa.SignASN1(rand.Reader, key, req.Digest.SHA384)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				// Respond as if a different key version signed the digest than the
				// one looked up and requested.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":                 otherKeyName,
					"signature":            sig,
					"signatureCrc32c":      fmt.Sprint(crc32.Checksum(sig, crcTable)),
					"verifiedDigestCrc32c": true,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{{
				Config:      config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
				ExpectError: regexp.MustCompile(`unexpected signing key`),
			}},
		})
	})

	t.Run("Google Cloud KMS rejects a malformed key version name", func(t *testing.T) {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{{
				Config:      config(`gcp_kms_key = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline"`),
				ExpectError: regexp.MustCompile(`must be a full key version\s+resource name`),
			}},
		})
	})

	t.Run("Google Cloud KMS retries a 429 response", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/12"
		key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
		crcTable := crc32.MakeTable(crc32.Castagnoli)
		var signAttempts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey":
				_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": "EC_SIGN_P384_SHA384", "pem": string(publicPEM)})
			case "POST /v1/" + keyName + ":asymmetricSign":
				if signAttempts.Add(1) == 1 {
					// Simulate GCP KMS RESOURCE_EXHAUSTED (e.g. HSM key quota) on the
					// first attempt; the client's retry policy should back off and
					// try again rather than failing the whole plan.
					w.WriteHeader(http.StatusTooManyRequests)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]any{"code": 429, "status": "RESOURCE_EXHAUSTED", "message": "quota exceeded"},
					})
					return
				}
				var req struct {
					Digest       struct{ SHA384 []byte }
					DigestCRC32C int64 `json:",string"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				sig, err := ecdsa.SignASN1(rand.Reader, key, req.Digest.SHA384)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"name":                 keyName,
					"signature":            sig,
					"signatureCrc32c":      fmt.Sprint(crc32.Checksum(sig, crcTable)),
					"verifiedDigestCrc32c": true,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{{
				Config: config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
				Check:  checkSignature(&key.PublicKey, keyName, jwa.ES384()),
			}},
		})

		// The test harness reads the data source more than once per step (plan,
		// apply, and a post-apply refresh), so only the very first call is made
		// to fail with 429; assert at least the one retry it forces, rather
		// than an exact count.
		if got := signAttempts.Load(); got < 2 {
			t.Errorf("AsymmetricSign called %d times, want at least 2 (an initial 429 followed by a retry)", got)
		}
	})

	t.Run("Google Cloud KMS rejects unsupported key algorithms", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/9"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey":
				_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": "GOOGLE_SYMMETRIC_ENCRYPTION", "pem": "unused"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{{
				Config:      config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
				ExpectError: regexp.MustCompile(`unsupported Google Cloud KMS signing\s+algorithm`),
			}},
		})
	})

	t.Run("Google Cloud KMS rejects an unparsable public key PEM", func(t *testing.T) {
		const keyName = "projects/test/locations/global/keyRings/ring/cryptoKeys/pipeline/cryptoKeyVersions/9"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/" + keyName + "/publicKey":
				_ = json.NewEncoder(w).Encode(map[string]string{"algorithm": "EC_SIGN_P256_SHA256", "pem": "not a valid pem"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
				"buildkite": providerserver.NewProtocol6WithError(signedStepsTestProvider{
					terraformProvider: &terraformProvider{version: "testing"},
					gcpOptions:        []option.ClientOption{option.WithEndpoint(server.URL), option.WithoutAuthentication()},
				}),
			},
			Steps: []resource.TestStep{{
				Config:      config(fmt.Sprintf("gcp_kms_key = %q", keyName)),
				ExpectError: regexp.MustCompile(`decoding Google Cloud KMS public\s+key PEM`),
			}},
		})
	})

	t.Run("rejects multiple KMS backends and JWKS options with KMS", func(t *testing.T) {
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config:      config("aws_kms_key = \"alias/pipeline\"\ngcp_kms_key = \"projects/example/key\""),
					ExpectError: regexp.MustCompile("Error: Invalid Attribute Combination"),
				},
				{
					Config:      config("aws_kms_key = \"alias/pipeline\"\njwks_file = \"keys.json\""),
					ExpectError: regexp.MustCompile("Error: Invalid Attribute Combination"),
				},
				{
					Config:      config("aws_kms_key = \"alias/pipeline\"\njwks = \"unused\""),
					ExpectError: regexp.MustCompile("Error: Invalid Attribute Combination"),
				},
				{
					Config:      config("gcp_kms_key = \"projects/example/key\"\njwks_key_id = \"local-key\""),
					ExpectError: regexp.MustCompile("Error: Invalid Attribute Combination"),
				},
			},
		})
	})
}

func writeToTempFile(t *testing.T, contents []byte) string {
	t.Helper()

	f, err := os.CreateTemp("", "test-jwks-*.json")
	if err != nil {
		t.Fatalf("Failed to create temporary file: %v", err)
	}
	t.Cleanup(func() {
		f.Close()
		os.Remove(f.Name())
	})

	if _, err := f.Write(contents); err != nil {
		t.Fatalf("Failed to write to temporary file: %v", err)
	}

	if err := f.Close(); err != nil {
		t.Fatalf("Failed to close temporary file: %v", err)
	}

	return f.Name()
}
