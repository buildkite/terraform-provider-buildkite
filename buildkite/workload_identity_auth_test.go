package buildkite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/shurcooL/graphql"
)

func unsetWorkloadIdentityVar(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	_ = os.Unsetenv(key)
}

func clearWorkloadIdentityEnv(t *testing.T) {
	t.Helper()
	unsetWorkloadIdentityVar(t, "BUILDKITE_API_TOKEN")
	unsetWorkloadIdentityVar(t, "BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID")
	unsetWorkloadIdentityVar(t, "BUILDKITE_OIDC_TOKEN_FILE")
	unsetWorkloadIdentityVar(t, "BUILDKITE_OAUTH_URL")
	unsetWorkloadIdentityVar(t, "BUILDKITE_JOB_ID")
	unsetWorkloadIdentityVar(t, "BUILDKITE_AGENT_JOB_API_SOCKET")
	unsetWorkloadIdentityVar(t, "BUILDKITE_AGENT_JOB_API_TOKEN")
}

func installFakeBuildkiteAgent(t *testing.T, scriptBody string) string {
	t.Helper()
	binDir := t.TempDir()
	agentPath := filepath.Join(binDir, "buildkite-agent")
	content := "#!/usr/bin/env bash\nset -euo pipefail\n" + scriptBody + "\n"
	if err := os.WriteFile(agentPath, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return agentPath
}

func TestUnitProviderWorkloadIdentityAgentCLIFlow(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	const (
		orgID          = "01900000-1111-2222-3333-444444444444"
		clientID       = "bkwi_client_123"
		exchangedToken = "bkwi_exchanged_via_agent_cli"
	)

	argsFile := filepath.Join(t.TempDir(), "agent-args.txt")
	countFile := filepath.Join(t.TempDir(), "agent-count.txt")
	installFakeBuildkiteAgent(t, fmt.Sprintf(`
printf '%%s\n' "$@" > %q
count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
echo "$count" > %q
printf '{"access_token":%q,"token_type":"Bearer","expires_in":900,"scope":"read_pipelines write_pipelines"}\n'
`, argsFile, countFile, countFile, countFile, exchangedToken))

	var graphqlCalls, restCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/graphql":
			graphqlCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+exchangedToken {
				http.Error(w, "missing bearer token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"data":{"organization":{"id":"org-graphql-id","uuid":%q}}}`, orgID)

		case "/v2/organizations/acme-inc/api-settings":
			restCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+exchangedToken {
				http.Error(w, "missing bearer token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"allowed_ip_addresses":"192.0.2.0/24"}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	t.Setenv("BUILDKITE_JOB_ID", "01900000-5555-6666-7777-888888888888")
	t.Setenv("BUILDKITE_AGENT_JOB_API_SOCKET", "/tmp/job-api.sock")

	oauthEndpoint := server.URL + "/oauth/token"
	config := fmt.Sprintf(`
		provider "buildkite" {
			organization = "acme-inc"
			graphql_url  = %q
			rest_url     = %q
			oauth_url    = %q
			workload_identity {
				client_id  = %q
				scopes     = ["write_pipelines", "read_pipelines"]
				expires_in = 900
			}
		}

		data "buildkite_organization" "current" {}
	`, server.URL+"/graphql", server.URL, oauthEndpoint, clientID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.buildkite_organization.current", "id", "org-graphql-id"),
					resource.TestCheckResourceAttr("data.buildkite_organization.current", "uuid", orgID),
					resource.TestCheckResourceAttr("data.buildkite_organization.current", "allowed_api_ip_addresses.0", "192.0.2.0/24"),
				),
			},
		},
	})

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read agent args: %v", err)
	}
	gotArgs := strings.Join(strings.Split(strings.TrimSpace(string(rawArgs)), "\n"), " ")
	wantArgs := fmt.Sprintf("api request-token --format json --client-id %s --oauth-endpoint %s --scope read_pipelines --scope write_pipelines --lifetime 900", clientID, oauthEndpoint)
	if gotArgs != wantArgs {
		t.Errorf("agent CLI args = %q, want %q", gotArgs, wantArgs)
	}
	if graphqlCalls.Load() == 0 || restCalls.Load() == 0 {
		t.Errorf("API calls = (%d graphql, %d rest), want both > 0", graphqlCalls.Load(), restCalls.Load())
	}
}

func TestUnitProviderWorkloadIdentityFileAndEnvConfig(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	tokenFile := filepath.Join(t.TempDir(), "oidc.jwt")
	if err := os.WriteFile(tokenFile, []byte("file-jwt-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var gotForm url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			if r.Header.Get("Authorization") != "" {
				http.Error(w, "unexpected Authorization header", http.StatusBadRequest)
				return
			}
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				http.Error(w, "unexpected Content-Type", http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			gotForm, _ = url.ParseQuery(string(body))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"bkwi_from_file","token_type":"Bearer","expires_in":600}`))
		case "/graphql":
			if r.Header.Get("Authorization") != "Bearer bkwi_from_file" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"organization":{"id":"org-id","uuid":"org-uuid"}}}`))
		case "/v2/organizations/acme/api-settings":
			if r.Header.Get("Authorization") != "Bearer bkwi_from_file" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"allowed_ip_addresses":""}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	t.Run("configured in HCL with file:// prefix, scopes, and expires_in without buildkite-agent", func(t *testing.T) {
		config := fmt.Sprintf(`
			provider "buildkite" {
				organization = "acme"
				graphql_url  = %q
				rest_url     = %q
				oauth_url    = %q
				workload_identity {
					client_id       = "bkwi_hcl"
					oidc_token_file = %q
					scopes          = ["write_pipelines", "read_pipelines"]
					expires_in      = 600
				}
			}

			data "buildkite_organization" "current" {}
		`, server.URL+"/graphql", server.URL, server.URL+"/oauth/token", "file://"+tokenFile)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: config,
					Check:  resource.TestCheckResourceAttr("data.buildkite_organization.current", "uuid", "org-uuid"),
				},
			},
		})

		if got := gotForm.Get("grant_type"); got != "client_credentials" {
			t.Errorf("grant_type = %q, want client_credentials", got)
		}
		if got := gotForm.Get("client_assertion_type"); got != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
			t.Errorf("client_assertion_type = %q, want jwt-bearer", got)
		}
		if got := gotForm.Get("client_assertion"); got != "file-jwt-token" {
			t.Errorf("client_assertion = %q, want file-jwt-token", got)
		}
		if got := gotForm.Get("scope"); got != "read_pipelines write_pipelines" {
			t.Errorf("scope = %q, want %q", got, "read_pipelines write_pipelines")
		}
		if got := gotForm.Get("expires_in"); got != "600" {
			t.Errorf("expires_in = %q, want 600", got)
		}
	})

	t.Run("configured via environment variables including empty api_token module variable", func(t *testing.T) {
		t.Setenv("BUILDKITE_ORGANIZATION_SLUG", "acme")
		t.Setenv("BUILDKITE_GRAPHQL_URL", server.URL+"/graphql")
		t.Setenv("BUILDKITE_REST_URL", server.URL)
		t.Setenv("BUILDKITE_OAUTH_URL", server.URL+"/oauth/token")
		t.Setenv("BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID", "bkwi_env")
		t.Setenv("BUILDKITE_OIDC_TOKEN_FILE", tokenFile)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: `
						provider "buildkite" {
							api_token = ""
						}
						data "buildkite_organization" "current" {}
					`,
					Check: resource.TestCheckResourceAttr("data.buildkite_organization.current", "uuid", "org-uuid"),
				},
			},
		})

		if got := gotForm.Get("client_id"); got != "bkwi_env" {
			t.Errorf("client_id = %q, want bkwi_env", got)
		}
		if gotForm.Has("expires_in") {
			t.Errorf("expires_in = %q, want omitted when unset", gotForm.Get("expires_in"))
		}
	})
}

func TestUnitProviderWorkloadIdentityValidation(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: `
					provider "buildkite" {
						organization = "acme"
						api_token    = "bkua_static"
						workload_identity {
							client_id = "bkwi_client"
						}
					}
					data "buildkite_organization" "current" {}
				`,
				ExpectError: regexp.MustCompile(`cannot be specified when`),
			},
			{
				Config: `
					provider "buildkite" {
						organization = "acme"
						workload_identity {}
					}
					data "buildkite_organization" "current" {}
				`,
				ExpectError: regexp.MustCompile(`workload_identity\.client_id or BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID`),
			},
			{
				Config: `
					provider "buildkite" {
						organization = "acme"
						workload_identity {
							client_id = "bkwi_client"
						}
					}
					data "buildkite_organization" "current" {}
				`,
				ExpectError: regexp.MustCompile(`BUILDKITE_JOB_ID is not set`),
			},
			{
				Config: `
					provider "buildkite" {
						organization = "acme"
						workload_identity {
							client_id       = "bkwi_client"
							oidc_token_file = "   "
						}
					}
					data "buildkite_organization" "current" {}
				`,
				ExpectError: regexp.MustCompile(`leading\s+or\s+trailing\s+whitespace`),
			},
			{
				Config: `
					provider "buildkite" {
						organization = "acme"
						workload_identity {
							client_id       = "bkwi_client"
							oidc_token_file = "/tmp/oidc.jwt"
							scopes          = ["   "]
						}
					}
					data "buildkite_organization" "current" {}
				`,
				ExpectError: regexp.MustCompile(`leading\s+or\s+trailing\s+whitespace`),
			},
			{
				Config: `
					provider "buildkite" {
						organization = "acme"
						workload_identity {
							client_id       = "bkwi_client"
							oidc_token_file = "/tmp/oidc.jwt"
							expires_in      = 3601
						}
					}
					data "buildkite_organization" "current" {}
				`,
				ExpectError: regexp.MustCompile(`between 1 and 3600`),
			},
			{
				Config: `
					resource "buildkite_workload_identity" "upstream" {
						name                   = "Upstream"
						description            = "Produces unknown client_id during plan"
						oidc_issuer            = "https://agent.buildkite.com"
						oidc_audience          = "https://api.buildkite.com/v2/organizations/org-1"
						oidc_subject           = "organization:acme:pipeline:deploy:*"
						grantable_token_scopes = ["read_pipelines"]
					}

					provider "buildkite" {
						alias        = "dynamic"
						organization = "acme"
						workload_identity {
							client_id = buildkite_workload_identity.upstream.client_id
						}
					}

					data "buildkite_organization" "via_unknown" {
						provider = buildkite.dynamic
					}
				`,
				ExpectError: regexp.MustCompile(`provider configuration contains\s+unknown values during plan`),
			},
		},
	})

	t.Run("BUILDKITE_API_TOKEN conflicts with workload_identity block", func(t *testing.T) {
		t.Setenv("BUILDKITE_API_TOKEN", "bkua_env")
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: `
						provider "buildkite" {
							organization = "acme"
							workload_identity {
								client_id = "bkwi_client"
							}
						}
						data "buildkite_organization" "current" {}
					`,
					ExpectError: regexp.MustCompile(`workload_identity conflicts with api_token and BUILDKITE_API_TOKEN`),
				},
			},
		})
	})

	t.Run("api_token conflicts with BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID", func(t *testing.T) {
		t.Setenv("BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID", "bkwi_env")
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: `
						provider "buildkite" {
							organization = "acme"
							api_token    = "bkua_static"
						}
						data "buildkite_organization" "current" {}
					`,
					ExpectError: regexp.MustCompile(`workload_identity conflicts with api_token and BUILDKITE_API_TOKEN`),
				},
			},
		})
	})

	t.Run("BUILDKITE_API_TOKEN conflicts with BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID", func(t *testing.T) {
		t.Setenv("BUILDKITE_API_TOKEN", "bkua_env")
		t.Setenv("BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID", "bkwi_env")
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: `
						provider "buildkite" {
							organization = "acme"
						}
						data "buildkite_organization" "current" {}
					`,
					ExpectError: regexp.MustCompile(`workload_identity conflicts with api_token and BUILDKITE_API_TOKEN`),
				},
			},
		})
	})

	t.Run("inside Buildkite job missing buildkite-agent on PATH fails", func(t *testing.T) {
		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		t.Setenv("PATH", t.TempDir())
		if _, err := newWorkloadIdentityTokenSource("bkwi_client", "", defaultOAuthEndpoint, "", nil, 0, DefaultTimeout); err == nil || !strings.Contains(err.Error(), "buildkite-agent executable not found") {
			t.Fatalf("missing buildkite-agent error = %v, want executable not found error", err)
		}
	})

	t.Run("older buildkite-agent without api request-token directs user to v4.23.0+ or oidc_token_file", func(t *testing.T) {
		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		installFakeBuildkiteAgent(t, `
echo 'buildkite-agent: unknown subcommand "api"' >&2
exit 1
`)
		src, err := newWorkloadIdentityTokenSource("bkwi_client", "", defaultOAuthEndpoint, "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		_, err = src.Token(t.Context())
		if err == nil || !strings.Contains(err.Error(), "v4.23.0") || !strings.Contains(err.Error(), "oidc_token_file") {
			t.Fatalf("older agent Token() = %v, want v4.23.0 / oidc_token_file message", err)
		}
	})

	t.Run("explicitly empty BUILDKITE_OAUTH_URL fails rather than defaulting to production", func(t *testing.T) {
		t.Setenv("BUILDKITE_OAUTH_URL", "")
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: `
						provider "buildkite" {
							organization = "acme"
							workload_identity {
								client_id       = "bkwi_client"
								oidc_token_file = "/tmp/oidc.jwt"
							}
						}
						data "buildkite_organization" "current" {}
					`,
					ExpectError: regexp.MustCompile(`invalid oauth_url ""`),
				},
			},
		})
	})
}

func TestWorkloadIdentityRenewalAndShortTTLs(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	t.Run("buildkite-agent CLI renews across REST and GraphQL and passes --skip-redaction when socket unset", func(t *testing.T) {
		t.Setenv("BUILDKITE_JOB_ID", "job-1")

		countFile := filepath.Join(t.TempDir(), "count.txt")
		argsFile := filepath.Join(t.TempDir(), "args.txt")
		installFakeBuildkiteAgent(t, fmt.Sprintf(`
printf '%%s ' "$@" > %q
count=0
if [ -f %q ]; then count=$(cat %q); fi
count=$((count + 1))
echo "$count" > %q
printf '{"access_token":"bkwi_agent_%%d","token_type":"Bearer","expires_in":1}\n' "$count"
`, argsFile, countFile, countFile, countFile))

		var activeCount atomic.Int32
		activeCount.Store(1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wantAuth := fmt.Sprintf("Bearer bkwi_agent_%d", activeCount.Load())
			if r.Header.Get("Authorization") != wantAuth {
				http.Error(w, "stale or missing token: "+r.Header.Get("Authorization"), http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/graphql" {
				_, _ = w.Write([]byte(`{"data":{"organization":{"id":"org-1"}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource("bkwi_client", "", server.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}

		client := NewClient(&clientConfig{
			org:        "acme",
			tokenFunc:  src.Token,
			graphqlURL: server.URL + "/graphql",
			restURL:    server.URL,
			maxRetries: 1,
		})

		var restResp struct{ OK bool }
		if err := client.makeRequest(t.Context(), http.MethodGet, "/v2/test", nil, &restResp); err != nil {
			t.Fatalf("first REST call failed: %v", err)
		}
		var gqlQuery struct {
			Organization struct{ ID graphql.ID } `graphql:"organization(slug: $slug)"`
		}
		if err := client.graphql.Query(t.Context(), &gqlQuery, map[string]any{"slug": "acme"}); err != nil {
			t.Fatalf("first GraphQL call failed: %v", err)
		}
		rawArgs, _ := os.ReadFile(argsFile)
		if !strings.Contains(string(rawArgs), "--skip-redaction") {
			t.Errorf("args without socket = %q, want --skip-redaction", string(rawArgs))
		}

		time.Sleep(600 * time.Millisecond)
		activeCount.Store(2)

		if err := client.makeRequest(t.Context(), http.MethodGet, "/v2/test", nil, &restResp); err != nil {
			t.Fatalf("renewed REST call failed: %v", err)
		}
		if err := client.graphql.Query(t.Context(), &gqlQuery, map[string]any{"slug": "acme"}); err != nil {
			t.Fatalf("renewed GraphQL call failed: %v", err)
		}
	})

	t.Run("oidc_token_file re-read on renewal, 60s buffer applied, and zero expires_in rejected", func(t *testing.T) {
		tokenFile := filepath.Join(t.TempDir(), "oidc.jwt")
		if err := os.WriteFile(tokenFile, []byte("file-jti-1\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var gotAssertions []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			gotAssertions = append(gotAssertions, form.Get("client_assertion"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":"bkwi_%d","expires_in":1}`, len(gotAssertions))
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, server.URL, "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}

		tok1, err := src.Token(t.Context())
		if err != nil || tok1 != "bkwi_1" {
			t.Fatalf("first token = (%q, %v), want bkwi_1", tok1, err)
		}

		if err := os.WriteFile(tokenFile, []byte("file-jti-2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(600 * time.Millisecond)

		tok2, err := src.Token(t.Context())
		if err != nil || tok2 != "bkwi_2" {
			t.Fatalf("second token = (%q, %v), want bkwi_2", tok2, err)
		}
		if len(gotAssertions) != 2 || gotAssertions[0] != "file-jti-1" || gotAssertions[1] != "file-jti-2" {
			t.Errorf("assertions = %v, want [file-jti-1 file-jti-2]", gotAssertions)
		}

		zeroServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"bkwi_zero"}`))
		}))
		defer zeroServer.Close()

		zeroSrc, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, zeroServer.URL, "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		zeroSrc.backoff = time.Millisecond
		if _, err := zeroSrc.Token(t.Context()); err == nil || !strings.Contains(err.Error(), "expires_in") {
			t.Fatalf("zero expires_in Token() = %v, want invalid expires_in error", err)
		}

		standardServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"bkwi_standard","expires_in":600}`))
		}))
		defer standardServer.Close()

		standardSrc, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, standardServer.URL, "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		if _, err := standardSrc.Token(t.Context()); err != nil {
			t.Fatalf("standard TTL Token() = %v", err)
		}
		after := time.Now()
		wantEarliest := before.Add(540 * time.Second)
		wantLatest := after.Add(540 * time.Second)
		if standardSrc.refreshAt.Before(wantEarliest) || standardSrc.refreshAt.After(wantLatest) {
			t.Errorf("refreshAt = %v, want 60s before 600s expiry (between %v and %v)", standardSrc.refreshAt, wantEarliest, wantLatest)
		}
	})
}

func TestWorkloadIdentityConcurrencyAndContextDeadlines(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	tokenFile := filepath.Join(t.TempDir(), "oidc.jwt")
	if err := os.WriteFile(tokenFile, []byte("shared-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("concurrent callers share one in-flight refusal without stampeding", func(t *testing.T) {
		var oauthCalls atomic.Int32
		release := make(chan struct{})
		started := make(chan struct{})
		var once sync.Once

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			oauthCalls.Add(1)
			once.Do(func() { close(started) })
			<-release
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"revoked"}`))
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, server.URL, "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}

		const callers = 8
		var wg sync.WaitGroup
		errs := make([]error, callers)
		for i := range callers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, errs[idx] = src.Token(t.Context())
			}(i)
		}
		<-started
		time.Sleep(20 * time.Millisecond)
		close(release)
		wg.Wait()

		if got := oauthCalls.Load(); got != 1 {
			t.Errorf("oauthCalls = %d, want 1 shared exchange across %d concurrent callers", got, callers)
		}
		for i, err := range errs {
			if err == nil || !strings.Contains(err.Error(), "revoked") {
				t.Errorf("caller %d err = %v, want revoked refusal", i, err)
			}
		}
	})

	t.Run("longer caller outlives a shorter callers expired lookup", func(t *testing.T) {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"bkwi_survived","expires_in":600}`))
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, server.URL, "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		src.backoff = time.Millisecond

		shortErr := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			_, err := src.Token(ctx)
			shortErr <- err
		}()
		for requests.Load() == 0 {
			time.Sleep(time.Millisecond)
		}

		longCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		tok, err := src.Token(longCtx)
		if err != nil || tok != "bkwi_survived" {
			t.Fatalf("long caller = (%q, %v), want bkwi_survived", tok, err)
		}
		if err := <-shortErr; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("short caller err = %v, want DeadlineExceeded", err)
		}
	})
}

func TestWorkloadIdentityRetryRefusalsAndRedirects(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	t.Run("transient 429 and per-attempt HTTP timeouts re-read oidc_token_file on each retry", func(t *testing.T) {
		tokenFile := filepath.Join(t.TempDir(), "rotating.jwt")
		if err := os.WriteFile(tokenFile, []byte("jti-1\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var (
			oauthCalls     atomic.Int32
			mu             sync.Mutex
			seenAssertions = map[string]bool{}
		)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			assertion := form.Get("client_assertion")
			mu.Lock()
			reused := seenAssertions[assertion]
			seenAssertions[assertion] = true
			mu.Unlock()
			if reused {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"jti already consumed"}`))
				return
			}

			call := oauthCalls.Add(1)
			_ = os.WriteFile(tokenFile, fmt.Appendf(nil, "jti-%d\n", call+1), 0o600)
			switch call {
			case 1:
				time.Sleep(80 * time.Millisecond)
				return
			case 2:
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("RateLimit-WorkloadIdentityTokenExchange-Reset", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded","error_description":"slow down"}`))
				return
			default:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"bkwi_recovered","expires_in":600}`))
			}
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, server.URL+"/oauth/token", "", nil, 0, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		src.httpClient.Timeout = 30 * time.Millisecond
		src.backoff = time.Millisecond

		tok, err := src.Token(t.Context())
		if err != nil {
			t.Fatalf("Token() error = %v", err)
		}
		if tok != "bkwi_recovered" {
			t.Errorf("token = %q, want bkwi_recovered", tok)
		}
		if oauthCalls.Load() != 3 {
			t.Errorf("oauthCalls = %d, want 3", oauthCalls.Load())
		}
	})

	t.Run("refusal and redirect statuses are classified as non-retryable", func(t *testing.T) {
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusMovedPermanently}) {
			t.Error("301 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusTemporaryRedirect}) {
			t.Error("307 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusBadRequest}) {
			t.Error("400 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusUnauthorized}) {
			t.Error("401 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusForbidden}) {
			t.Error("403 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusNotFound}) {
			t.Error("404 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusGone}) {
			t.Error("410 should not be retryable")
		}
		if isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusUnprocessableEntity}) {
			t.Error("422 should not be retryable")
		}
		if !isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusRequestTimeout}) {
			t.Error("408 should be retryable")
		}
		if !isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusTooManyRequests}) {
			t.Error("429 should be retryable")
		}
		if !isRetryableTokenError(&tokenHTTPError{statusCode: http.StatusServiceUnavailable}) {
			t.Error("503 should be retryable")
		}
	})

	t.Run("redirects do not replay OIDC assertions or leak bearer tokens cross-origin", func(t *testing.T) {
		tokenFile := filepath.Join(t.TempDir(), "oidc.jwt")
		if err := os.WriteFile(tokenFile, []byte("secret-oidc-jwt\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var targetSawBody, targetSawAuth atomic.Bool
		redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "secret-oidc-jwt") {
				targetSawBody.Store(true)
			}
			if r.Header.Get("Authorization") != "" {
				targetSawAuth.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer redirectTarget.Close()

		var oauthRedirectCalls atomic.Int32
		oauthRedirectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			oauthRedirectCalls.Add(1)
			http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusTemporaryRedirect)
		}))
		defer oauthRedirectServer.Close()

		redirectSrc, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, oauthRedirectServer.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		redirectSrc.backoff = time.Millisecond
		if _, err := redirectSrc.Token(t.Context()); err == nil || !strings.Contains(err.Error(), "status: 307") {
			t.Fatalf("redirected OAuth Token() = %v, want status 307 error", err)
		}
		if oauthRedirectCalls.Load() != 1 {
			t.Errorf("oauthRedirectCalls = %d, want 1", oauthRedirectCalls.Load())
		}
		if targetSawBody.Load() {
			t.Error("307 redirect replayed OIDC client_assertion to cross-origin target")
		}

		apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/oauth/token" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"bkwi_sensitive","expires_in":600}`))
				return
			}
			http.Redirect(w, r, redirectTarget.URL+"/redirected", http.StatusFound)
		}))
		defer apiServer.Close()

		apiSrc, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, apiServer.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		client := NewClient(&clientConfig{
			org:        "acme",
			tokenFunc:  apiSrc.Token,
			graphqlURL: apiServer.URL + "/graphql",
			restURL:    apiServer.URL,
			maxRetries: 1,
		})
		var out map[string]any
		if err := client.makeRequest(t.Context(), http.MethodGet, "/v2/test", nil, &out); err != nil {
			t.Fatalf("redirected API call failed: %v", err)
		}
		if targetSawAuth.Load() {
			t.Error("cross-origin API redirect forwarded Authorization bearer token")
		}
	})

	t.Run("OAuth and CLI refusals fail without retrying and never leak tokens or drop state", func(t *testing.T) {
		tokenFile := filepath.Join(t.TempDir(), "oidc.jwt")
		if err := os.WriteFile(tokenFile, []byte("static-jwt\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var oauthCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			oauthCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"Workload identity not found","access_token":"bkwi_must_stay_hidden"}`))
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, server.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		src.backoff = time.Millisecond

		client := NewClient(&clientConfig{
			org:        "acme",
			tokenFunc:  src.Token,
			graphqlURL: server.URL + "/graphql",
			restURL:    server.URL,
			maxRetries: 3,
		})
		client.restRetry.RetryWaitMin = time.Millisecond
		client.restRetry.RetryWaitMax = time.Millisecond
		client.graphqlRetry.RetryWaitMin = time.Millisecond
		client.graphqlRetry.RetryWaitMax = time.Millisecond

		restErr := client.makeRequest(t.Context(), http.MethodGet, "/v2/organizations/acme/clusters", nil, nil)
		if restErr == nil || oauthCalls.Load() != 1 {
			t.Fatalf("REST err = %v, oauthCalls = %d, want 1 unretried refusal", restErr, oauthCalls.Load())
		}
		if !strings.Contains(restErr.Error(), "Workload identity not found") || strings.Contains(restErr.Error(), "bkwi_must_stay_hidden") {
			t.Errorf("unexpected REST error formatting: %q", restErr)
		}
		if isResourceNotFoundError(restErr) {
			t.Errorf("isResourceNotFoundError(restErr) = true, want false: %v", restErr)
		}

		var gqlQuery struct {
			Organization struct{ ID graphql.ID } `graphql:"organization(slug: $slug)"`
		}
		gqlErr := client.graphql.Query(t.Context(), &gqlQuery, map[string]any{"slug": "acme"})
		if gqlErr == nil || oauthCalls.Load() != 2 {
			t.Fatalf("GraphQL err = %v, oauthCalls = %d, want 2 total (1 per call)", gqlErr, oauthCalls.Load())
		}
		if isResourceNotFoundError(gqlErr) {
			t.Errorf("isResourceNotFoundError(gqlErr) = true, want false: %v", gqlErr)
		}

		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		cliCallsFile := filepath.Join(t.TempDir(), "cli-calls.txt")
		installFakeBuildkiteAgent(t, fmt.Sprintf(`
echo x >> %q
echo 'Fatal error: Client assertion audience does not match' >&2
exit 77
`, cliCallsFile))

		cliSrc, err := newWorkloadIdentityTokenSource("bkwi_client", "", server.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		_, err = cliSrc.Token(t.Context())
		if err == nil || !strings.Contains(err.Error(), "Client assertion audience does not match") {
			t.Fatalf("CLI refusal = %v, want error containing refusal message", err)
		}
		cliCalls, _ := os.ReadFile(cliCallsFile)
		if strings.Count(string(cliCalls), "x") != 1 {
			t.Errorf("CLI invoked %d times on exit 77, want 1", strings.Count(string(cliCalls), "x"))
		}

		malformedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"bkwi_partial_secret_leak"`))
		}))
		defer malformedServer.Close()

		malformedSrc, err := newWorkloadIdentityTokenSource("bkwi_client", tokenFile, malformedServer.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		malformedSrc.backoff = time.Millisecond
		if _, err := malformedSrc.Token(t.Context()); err == nil || strings.Contains(err.Error(), "bkwi_partial_secret_leak") {
			t.Errorf("malformed 200 Token() = %v, want error without leaked secret", err)
		}

		emptyFile := filepath.Join(t.TempDir(), "empty.jwt")
		if err := os.WriteFile(emptyFile, []byte("   \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		emptySrc, err := newWorkloadIdentityTokenSource("bkwi_client", emptyFile, malformedServer.URL+"/oauth/token", "", nil, 0, DefaultTimeout)
		if err != nil {
			t.Fatal(err)
		}
		emptySrc.backoff = 10 * time.Second
		start := time.Now()
		if _, err := emptySrc.Token(t.Context()); err == nil || !strings.Contains(err.Error(), "is empty") || time.Since(start) > time.Second {
			t.Errorf("empty file Token() = %v in %s, want immediate empty error", err, time.Since(start))
		}
	})
}
