package buildkite

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/buildkite/go-pipeline"
	"github.com/buildkite/go-pipeline/jwkutil"
	"github.com/buildkite/go-pipeline/signature"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
)

const signedStepsResourceAddress = "buildkite_signed_pipeline_steps.ci"

func signedStepsResourceConfig(repository, unsignedSteps, keySource string) string {
	return signedStepsOfflineProvider + fmt.Sprintf(`
resource "buildkite_signed_pipeline_steps" "ci" {
  repository     = %q
  unsigned_steps = %q
  %s
}
`, repository, unsignedSteps, keySource)
}

// verifySignedSteps checks every command step verifies against keys for repository.
func verifySignedSteps(keys jwk.Set, repository string) tfresource.TestCheckFunc {
	return tfresource.TestCheckResourceAttrWith(signedStepsResourceAddress, "steps", func(got string) error {
		p, err := pipeline.Parse(strings.NewReader(got))
		if err != nil {
			return err
		}
		for _, s := range p.Steps {
			step, ok := s.(*pipeline.CommandStep)
			if !ok {
				return fmt.Errorf("got %T, want *pipeline.CommandStep", s)
			}
			if err := signature.VerifyStep(context.Background(), step, keys, repository, signature.WithEnv(p.Env.ToMap())); err != nil {
				return err
			}
		}
		return nil
	})
}

// captureSteps saves the signed steps so a later step can require them unchanged or changed.
func captureSteps(into *string) tfresource.TestCheckFunc {
	return func(s *terraform.State) error {
		*into = s.RootModule().Resources[signedStepsResourceAddress].Primary.Attributes["steps"]
		return nil
	}
}

func requireSteps(previous *string, same bool) tfresource.TestCheckFunc {
	return tfresource.TestCheckResourceAttrWith(signedStepsResourceAddress, "steps", func(got string) error {
		if (got == *previous) != same {
			return fmt.Errorf("signed steps unchanged = %t, want %t", got == *previous, same)
		}
		return nil
	})
}

func publicJWKS(t *testing.T, public any, kid string, alg jwa.SignatureAlgorithm) jwk.Set {
	t.Helper()
	key, err := jwk.Import[jwk.Key](public)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, kid); err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.AlgorithmKey, alg); err != nil {
		t.Fatal(err)
	}
	keys := jwk.NewSet()
	if err := keys.AddKey(key); err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestBuildkiteSignedPipelineStepsResourceAWSKMS(t *testing.T) {
	const repository = "git@github.com:example/pipeline.git"
	const otherRepository = "git@github.com:example/other.git"
	const steps = "env:\n  GREETING: hello\nsteps:\n- command: echo hello\n"
	const changedSteps = "env:\n  GREETING: hello\nsteps:\n- command: echo changed\n"
	const alias = "alias/pipeline-signing"
	const arn = "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	// Every KMS call is counted, and denied unless the current step allows it, so a
	// plan or refresh that signs fails the step and moves the count.
	var calls, allowed atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		if allowed.Load() == 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"__type":"AccessDeniedException","message":"signing is not allowed in this step"}`))
			return
		}
		var req struct{ Message []byte }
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
			_ = json.NewEncoder(w).Encode(map[string]any{"KeyId": arn, "Signature": sig, "SigningAlgorithm": "ECDSA_SHA_256"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "test-access-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret-key")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ENDPOINT_URL_KMS", server.URL)
	t.Setenv("AWS_MAX_ATTEMPTS", "1")
	dir := t.TempDir()
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "no-credentials"))
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "no-config"))
	t.Setenv("AWS_PROFILE", "")

	keys := publicJWKS(t, &key.PublicKey, arn, jwa.ES256())
	keySource := fmt.Sprintf("aws_kms_key = %q", alias)
	setAccess := func(allow bool) func() {
		return func() {
			if allow {
				allowed.Store(1)
			} else {
				allowed.Store(0)
			}
			calls.Store(0)
		}
	}
	// One GetPublicKey plus one Sign per command step.
	wantCalls := func(n int64) tfresource.TestCheckFunc {
		return func(*terraform.State) error {
			if got := calls.Load(); got != n {
				return fmt.Errorf("got %d KMS calls, want %d", got, n)
			}
			return nil
		}
	}

	var signed string
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		Steps: []tfresource.TestStep{
			{
				PreConfig:          setAccess(false),
				Config:             signedStepsResourceConfig(repository, steps, keySource),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				PreConfig: setAccess(true),
				Config:    signedStepsResourceConfig(repository, steps, keySource),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectUnknownValue(signedStepsResourceAddress, tfjsonpath.New("steps"))},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(verifySignedSteps(keys, repository), wantCalls(2), captureSteps(&signed)),
			},
			{
				// Refreshing and planning an unchanged configuration makes no KMS calls.
				PreConfig: setAccess(false),
				Config:    signedStepsResourceConfig(repository, steps, keySource),
				PlanOnly:  true,
			},
			{
				PreConfig:          setAccess(false),
				Config:             signedStepsResourceConfig(repository, changedSteps, keySource),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				PreConfig:   setAccess(false),
				Config:      signedStepsResourceConfig(repository, changedSteps, keySource),
				ExpectError: regexp.MustCompile(`AccessDeniedException`),
			},
			{
				// The failed update kept the previous inputs and signed steps, so the
				// original configuration applies as a no-op without signing.
				PreConfig: setAccess(false),
				Config:    signedStepsResourceConfig(repository, steps, keySource),
				Check:     tfresource.ComposeAggregateTestCheckFunc(requireSteps(&signed, true), wantCalls(0)),
			},
			{
				PreConfig: setAccess(true),
				Config:    signedStepsResourceConfig(repository, changedSteps, keySource),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(signedStepsResourceAddress, plancheck.ResourceActionUpdate),
						plancheck.ExpectUnknownValue(signedStepsResourceAddress, tfjsonpath.New("steps")),
					},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(verifySignedSteps(keys, repository), wantCalls(2), requireSteps(&signed, false), captureSteps(&signed)),
			},
			{
				// A new repository must never reuse a signature bound to the old one.
				PreConfig: setAccess(true),
				Config:    signedStepsResourceConfig(otherRepository, changedSteps, keySource),
				Check:     tfresource.ComposeAggregateTestCheckFunc(verifySignedSteps(keys, otherRepository), wantCalls(2), requireSteps(&signed, false)),
			},
			{
				// Destroy makes no KMS calls.
				PreConfig: setAccess(false),
				Config:    signedStepsOfflineProvider,
				Check:     wantCalls(0),
			},
		},
	})
}

func TestBuildkiteSignedPipelineStepsResourceJWKSFile(t *testing.T) {
	const repository = "git@github.com:example/pipeline.git"
	const steps = "steps:\n- command: echo one\n- command: echo two\n"

	privateKeys, publicKeys, err := jwkutil.NewKeyPair("ci-key", jwa.ES512())
	if err != nil {
		t.Fatal(err)
	}
	privateJWKS, err := json.Marshal(privateKeys)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "jwks.json")
	writeKey := func() {
		if err := os.WriteFile(keyFile, privateJWKS, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removeKey := func() {
		if err := os.Remove(keyFile); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	keySource := fmt.Sprintf("jwks_file = %q\n  jwks_key_id = \"ci-key\"", keyFile)
	config := signedStepsResourceConfig(repository, steps, keySource)
	rotationConfig := func(version string) string {
		return signedStepsResourceConfig(repository, steps, keySource+`
  lifecycle {
    replace_triggered_by = [terraform_data.signing_key]
  }`) + fmt.Sprintf(`resource "terraform_data" "signing_key" { input = %q }`, version)
	}

	var signed string
	tfresource.UnitTest(t, tfresource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		Steps: []tfresource.TestStep{
			{
				// Planning never reads the key file.
				PreConfig:          removeKey,
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				PreConfig: writeKey,
				Config:    config,
				Check:     tfresource.ComposeAggregateTestCheckFunc(verifySignedSteps(publicKeys, repository), captureSteps(&signed)),
			},
			{
				// Refresh, plan, and a no-op apply never read the key file.
				PreConfig: removeKey,
				Config:    config,
				Check:     requireSteps(&signed, true),
			},
			{
				// -replace signs again even though no input changed. ES512 signatures
				// differ on every run, so a new signature shows that signing ran.
				PreConfig: writeKey,
				Config:    config,
				Taint:     []string{signedStepsResourceAddress},
				Check:     tfresource.ComposeAggregateTestCheckFunc(verifySignedSteps(publicKeys, repository), requireSteps(&signed, false), captureSteps(&signed)),
			},
			{
				// Adding the trigger alone keeps the signature, so it can't need the key.
				PreConfig: removeKey,
				Config:    rotationConfig("1"),
				Check:     requireSteps(&signed, true),
			},
			{
				// The documented rotation pattern: bumping the version signs again.
				PreConfig: writeKey,
				Config:    rotationConfig("2"),
				Check:     tfresource.ComposeAggregateTestCheckFunc(verifySignedSteps(publicKeys, repository), requireSteps(&signed, false)),
			},
		},
	})
}

func TestBuildkiteSignedPipelineStepsResourceValidation(t *testing.T) {
	const repository = "git@github.com:example/pipeline.git"
	const steps = "steps:\n- command: echo hello\n"

	// Plan-time cases run as PlanOnly, so a check that slips to apply fails them.
	for name, tc := range map[string]struct {
		steps, keySource, wantError string
		atApply                     bool
	}{
		"no key":                            {steps: steps, keySource: "", wantError: `Missing Attribute Configuration`},
		"two keys":                          {steps: steps, keySource: "aws_kms_key = \"alias/a\"\n  jwks_file = \"/nonexistent\"", wantError: `Error: Invalid Attribute Combination`},
		"key ID without a JWKS file":        {steps: steps, keySource: "aws_kms_key = \"alias/a\"\n  jwks_key_id = \"ci-key\"", wantError: `Attribute "jwks_file" must be specified when "jwks_key_id" is\s+specified`},
		"environment interpolation":         {steps: "steps:\n- command: echo $SECRET\n", keySource: "aws_kms_key = \"alias/a\"", wantError: `Environment interpolations are not allowed`},
		"unparseable steps":                 {steps: "steps: 5\n", keySource: "aws_kms_key = \"alias/a\"", wantError: `Unable to parse pipeline steps`},
		"partial Google Cloud KMS key name": {steps: steps, keySource: "gcp_kms_key = \"projects/p/locations/l/keyRings/r/cryptoKeys/k\"", wantError: `must be a full key version\s+resource name`},
		// terraform_data outputs are unknown until apply.
		// Terraform validates again during apply, before Create signs anything.
		"key ID that resolves at apply": {steps: steps, keySource: "aws_kms_key = \"alias/a\"\n  jwks_key_id = terraform_data.late.output", wantError: `Attribute "jwks_file" must be specified when "jwks_key_id" is\s+specified`, atApply: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tfresource.UnitTest(t, tfresource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []tfresource.TestStep{{
					Config:      signedStepsResourceConfig(repository, tc.steps, tc.keySource) + `resource "terraform_data" "late" { input = "ci-key" }`,
					PlanOnly:    !tc.atApply,
					ExpectError: regexp.MustCompile(tc.wantError),
				}},
			})
		})
	}
}

func TestAccBuildkiteSignedPipelineStepsResourceMigration(t *testing.T) {
	const repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
	const steps = "steps:\n- label: \":pipeline:\"\n  command: buildkite-agent pipeline upload\n"
	privateKeys, publicKeys, err := jwkutil.NewKeyPair("ci-key", jwa.ES512())
	if err != nil {
		t.Fatal(err)
	}
	privateJWKS, err := json.Marshal(privateKeys)
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "jwks.json")
	if err := os.WriteFile(keyFile, privateJWKS, 0o600); err != nil {
		t.Fatal(err)
	}
	pipelineName := acctest.RandString(12)
	config := func(kind, reference string) string {
		return fmt.Sprintf(`
%[1]s "buildkite_signed_pipeline_steps" "ci" {
  repository     = %[2]q
  jwks_file      = %[3]q
  unsigned_steps = %[4]q
}

resource "buildkite_pipeline" "pipeline" {
  name       = %[5]q
  repository = %[2]q
  steps      = %[6]s.steps
}
`, kind, repository, keyFile, steps, pipelineName, reference)
	}

	tfresource.ParallelTest(t, tfresource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy:             testAccCheckPipelineDestroy,
		Steps: []tfresource.TestStep{
			{
				// The data source signs ES512 again on every plan, so its pipeline never
				// plans clean. This is the drift the resource removes.
				Config:             config("data", "data.buildkite_signed_pipeline_steps.ci"),
				ExpectNonEmptyPlan: true,
			},
			{
				// Moving to the resource signs once more, so the pipeline updates once.
				Config: config("resource", signedStepsResourceAddress),
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction(signedStepsResourceAddress, plancheck.ResourceActionCreate),
						plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(
					verifySignedSteps(publicKeys, repository),
					tfresource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "steps", signedStepsResourceAddress, "steps"),
				),
			},
		},
	})
}
