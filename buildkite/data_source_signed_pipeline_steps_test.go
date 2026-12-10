package buildkite

import (
	"context"
	"crypto/mldsa"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/MakeNowJust/heredoc"
	"github.com/buildkite/go-pipeline"
	"github.com/buildkite/go-pipeline/jwkutil"
	"github.com/buildkite/go-pipeline/signature"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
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

func TestBuildkiteSignedPipelineStepsDataSource(t *testing.T) {
	const offlineProvider = `
provider "buildkite" {
    organization = "test-org"
    api_token    = "test-token"
    graphql_url  = "http://127.0.0.1:1/graphql"
    rest_url     = "http://127.0.0.1:1/v2"
    max_retries  = 0
}
`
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
