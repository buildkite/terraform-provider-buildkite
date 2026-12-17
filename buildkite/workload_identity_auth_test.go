package buildkite

import (
	"encoding/json"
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
	"golang.org/x/oauth2"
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
	unsetWorkloadIdentityVar(t, "BUILDKITE_AGENT_ENDPOINT")
	unsetWorkloadIdentityVar(t, "BUILDKITE_AGENT_ACCESS_TOKEN")
	unsetWorkloadIdentityVar(t, "BUILDKITE_ORGANIZATION_ID")
}

func TestDefaultOIDCAudience(t *testing.T) {
	t.Parallel()

	const orgID = "01900000-1111-2222-3333-444444444444"
	if got, want := defaultOIDCAudience("https://buildkite.com/oauth/token", orgID), "https://api.buildkite.com/v2/organizations/"+orgID; got != want {
		t.Errorf("prod audience = %q, want %q", got, want)
	}
	if got, want := defaultOIDCAudience("http://buildkite.localhost:3000/oauth/token", orgID), "http://api.buildkite.localhost:3000/v2/organizations/"+orgID; got != want {
		t.Errorf("dev audience = %q, want %q", got, want)
	}
	if got, want := defaultOIDCAudience("https://staging.buildkite.com/oauth/token", orgID), "https://api.staging.buildkite.com/v2/organizations/"+orgID; got != want {
		t.Errorf("staging audience = %q, want %q", got, want)
	}
	if got, want := defaultOIDCAudience("https://api.buildkite.com/oauth/token", orgID), "https://api.buildkite.com/v2/organizations/"+orgID; got != want {
		t.Errorf("api-prefixed audience = %q, want %q", got, want)
	}
	if got, want := defaultOIDCAudience("http://127.0.0.1:45678/oauth/token", orgID), "https://api.buildkite.com/v2/organizations/"+orgID; got != want {
		t.Errorf("loopback IP audience = %q, want %q", got, want)
	}
	if got, want := defaultOIDCAudience("http://localhost:3000/oauth/token", orgID), "https://api.buildkite.com/v2/organizations/"+orgID; got != want {
		t.Errorf("localhost audience = %q, want %q", got, want)
	}
}

func TestUnitProviderWorkloadIdentityJobOIDCFlow(t *testing.T) {
	clearWorkloadIdentityEnv(t)

	const (
		orgID            = "01900000-1111-2222-3333-444444444444"
		jobID            = "01900000-5555-6666-7777-888888888888"
		agentAccessToken = "bkaa_agent_secret_token"
		clientID         = "bkwi_client_123"
		mintedJWT        = "header.payload.signature"
		exchangedToken   = "bkwi_exchanged_api_token"
	)

	var (
		oidcCalls    atomic.Int32
		oauthCalls   atomic.Int32
		graphqlCalls atomic.Int32
		restCalls    atomic.Int32
		gotOIDCAuth  string
		gotOIDCBody  map[string]any
		gotOAuthForm url.Values
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v3/jobs/" + jobID + "/oidc/tokens":
			oidcCalls.Add(1)
			gotOIDCAuth = r.Header.Get("Authorization")
			if err := json.NewDecoder(r.Body).Decode(&gotOIDCBody); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"token":%q}`, mintedJWT)

		case "/oauth/token":
			oauthCalls.Add(1)
			if r.Header.Get("Authorization") != "" {
				http.Error(w, "unexpected Authorization header", http.StatusBadRequest)
				return
			}
			if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				http.Error(w, "unexpected Content-Type", http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			gotOAuthForm, _ = url.ParseQuery(string(body))
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":1200}`, exchangedToken)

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

	t.Setenv("BUILDKITE_JOB_ID", jobID)
	t.Setenv("BUILDKITE_AGENT_ENDPOINT", server.URL+"/agent/v3/")
	t.Setenv("BUILDKITE_AGENT_ACCESS_TOKEN", agentAccessToken)
	t.Setenv("BUILDKITE_ORGANIZATION_ID", orgID)

	config := fmt.Sprintf(`
		provider "buildkite" {
			organization = "acme-inc"
			graphql_url  = %q
			rest_url     = %q
			oauth_url    = %q
			workload_identity {
				client_id = %q
			}
		}

		data "buildkite_organization" "current" {}
	`, server.URL+"/graphql", server.URL, server.URL+"/oauth/token", clientID)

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

	if gotOIDCAuth != "Token "+agentAccessToken {
		t.Errorf("Agent OIDC Authorization = %q, want %q", gotOIDCAuth, "Token "+agentAccessToken)
	}
	if got := gotOIDCBody["audience"]; got != "https://api.buildkite.com/v2/organizations/"+orgID {
		t.Errorf("OIDC audience = %v, want %q", got, "https://api.buildkite.com/v2/organizations/"+orgID)
	}
	if got := gotOIDCBody["lifetime"]; got != float64(3600) {
		t.Errorf("OIDC lifetime = %v, want 3600", got)
	}
	if got := gotOAuthForm.Get("grant_type"); got != "client_credentials" {
		t.Errorf("grant_type = %q, want client_credentials", got)
	}
	if got := gotOAuthForm.Get("client_id"); got != clientID {
		t.Errorf("client_id = %q, want %q", got, clientID)
	}
	if got := gotOAuthForm.Get("client_assertion_type"); got != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" {
		t.Errorf("client_assertion_type = %q, want jwt-bearer", got)
	}
	if got := gotOAuthForm.Get("client_assertion"); got != mintedJWT {
		t.Errorf("client_assertion = %q, want %q", got, mintedJWT)
	}
	if gotOAuthForm.Has("scope") {
		t.Errorf("scope = %q, want omitted when unset", gotOAuthForm.Get("scope"))
	}
	if graphqlCalls.Load() == 0 || restCalls.Load() == 0 {
		t.Errorf("API calls = (%d graphql, %d rest), want both > 0", graphqlCalls.Load(), restCalls.Load())
	}
	if oidcCalls.Load() != oauthCalls.Load() {
		t.Errorf("oidcCalls = %d, oauthCalls = %d, want 1:1 cached exchange", oidcCalls.Load(), oauthCalls.Load())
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
			body, _ := io.ReadAll(r.Body)
			gotForm, _ = url.ParseQuery(string(body))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"bkwi_from_file","token_type":"Bearer","expires_in":1200}`))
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

	t.Run("configured in HCL with scopes", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)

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
				}
			}

			data "buildkite_organization" "current" {}
		`, server.URL+"/graphql", server.URL, server.URL+"/oauth/token", tokenFile)

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: config,
					Check:  resource.TestCheckResourceAttr("data.buildkite_organization.current", "uuid", "org-uuid"),
				},
			},
		})

		if got := gotForm.Get("client_assertion"); got != "file-jwt-token" {
			t.Errorf("client_assertion = %q, want file-jwt-token", got)
		}
		if got := gotForm.Get("scope"); got != "read_pipelines write_pipelines" {
			t.Errorf("scope = %q, want %q", got, "read_pipelines write_pipelines")
		}
	})

	t.Run("configured purely via environment variables", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)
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
						provider "buildkite" {}
						data "buildkite_organization" "current" {}
					`,
					Check: resource.TestCheckResourceAttr("data.buildkite_organization.current", "uuid", "org-uuid"),
				},
			},
		})

		if got := gotForm.Get("client_id"); got != "bkwi_env" {
			t.Errorf("client_id = %q, want bkwi_env", got)
		}
	})
}

func TestUnitProviderWorkloadIdentityValidation(t *testing.T) {
	t.Run("api_token and workload_identity block conflict", func(t *testing.T) {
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
			},
		})
	})

	t.Run("BUILDKITE_API_TOKEN conflicts with workload_identity block", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)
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
		clearWorkloadIdentityEnv(t)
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
		clearWorkloadIdentityEnv(t)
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

	t.Run("missing client_id fails", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)
		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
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
			},
		})
	})

	t.Run("outside Buildkite job without oidc_token_file fails", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)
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
					ExpectError: regexp.MustCompile(`BUILDKITE_JOB_ID is not set`),
				},
			},
		})
	})

	t.Run("inside Buildkite job missing BUILDKITE_ORGANIZATION_ID fails", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)
		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		t.Setenv("BUILDKITE_AGENT_ENDPOINT", "https://agent.buildkite.com/v3")
		t.Setenv("BUILDKITE_AGENT_ACCESS_TOKEN", "bkaa_tok")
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
					ExpectError: regexp.MustCompile(`BUILDKITE_ORGANIZATION_ID must be set`),
				},
			},
		})
	})
}

func TestWorkloadIdentityRenewalMintsFreshOIDCToken(t *testing.T) {
	t.Run("job OIDC minting", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)

		var (
			oidcMints      atomic.Int32
			mu             sync.Mutex
			seenAssertions = map[string]bool{}
			oauthExchanges int
			activeToken    string
		)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/jobs/job-1/oidc/tokens":
				n := oidcMints.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"token":"jwt-jti-%d"}`, n)

			case "/oauth/token":
				body, _ := io.ReadAll(r.Body)
				form, _ := url.ParseQuery(string(body))
				assertion := form.Get("client_assertion")

				mu.Lock()
				if seenAssertions[assertion] {
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"jti already consumed"}`))
					return
				}
				seenAssertions[assertion] = true
				oauthExchanges++
				n := oauthExchanges
				tok := fmt.Sprintf("bkwi_token_%d", n)
				activeToken = tok
				mu.Unlock()

				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":16}`, tok)

			case "/v2/test":
				mu.Lock()
				wantAuth := "Bearer " + activeToken
				mu.Unlock()
				if r.Header.Get("Authorization") != wantAuth {
					http.Error(w, "stale or missing token", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))

			case "/graphql":
				mu.Lock()
				wantAuth := "Bearer " + activeToken
				mu.Unlock()
				if r.Header.Get("Authorization") != wantAuth {
					http.Error(w, "stale or missing token", http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"organization":{"id":"org-1"}}}`))

			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		t.Setenv("BUILDKITE_AGENT_ENDPOINT", server.URL)
		t.Setenv("BUILDKITE_AGENT_ACCESS_TOKEN", "bkaa_tok")
		t.Setenv("BUILDKITE_ORGANIZATION_ID", "org-uuid")

		src, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID: "bkwi_client",
			oauthURL: server.URL + "/oauth/token",
		})
		if err != nil {
			t.Fatal(err)
		}

		client := NewClient(&clientConfig{
			org:         "acme",
			tokenSource: oauth2.ReuseTokenSourceWithExpiry(nil, src, workloadIdentityTokenExpiryBuffer),
			graphqlURL:  server.URL + "/graphql",
			restURL:     server.URL,
			maxRetries:  1,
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
		if got := oidcMints.Load(); got != 1 {
			t.Fatalf("oidcMints before expiry = %d, want 1", got)
		}

		time.Sleep(1200 * time.Millisecond)

		if err := client.makeRequest(t.Context(), http.MethodGet, "/v2/test", nil, &restResp); err != nil {
			t.Fatalf("renewed REST call failed: %v", err)
		}
		if err := client.graphql.Query(t.Context(), &gqlQuery, map[string]any{"slug": "acme"}); err != nil {
			t.Fatalf("renewed GraphQL call failed: %v", err)
		}
		if got := oidcMints.Load(); got != 2 {
			t.Fatalf("oidcMints after renewal = %d, want 2", got)
		}
	})

	t.Run("oidc_token_file re-read on renewal", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)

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
			_, _ = fmt.Fprintf(w, `{"access_token":"bkwi_%d","token_type":"Bearer","expires_in":16}`, len(gotAssertions))
		}))
		defer server.Close()

		src, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID:      "bkwi_client",
			oidcTokenFile: tokenFile,
			oauthURL:      server.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		reusable := oauth2.ReuseTokenSourceWithExpiry(nil, src, workloadIdentityTokenExpiryBuffer)

		tok1, err := reusable.Token()
		if err != nil || tok1.AccessToken != "bkwi_1" {
			t.Fatalf("first token = (%v, %v), want bkwi_1", tok1, err)
		}

		if err := os.WriteFile(tokenFile, []byte("file-jti-2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1200 * time.Millisecond)

		tok2, err := reusable.Token()
		if err != nil || tok2.AccessToken != "bkwi_2" {
			t.Fatalf("second token = (%v, %v), want bkwi_2", tok2, err)
		}
		if len(gotAssertions) != 2 || gotAssertions[0] != "file-jti-1" || gotAssertions[1] != "file-jti-2" {
			t.Errorf("assertions = %v, want [file-jti-1 file-jti-2]", gotAssertions)
		}
	})
}

func TestWorkloadIdentityRetryAndRefusals(t *testing.T) {
	t.Run("transient OAuth failure retries with newly minted OIDC token and honors RateLimit-WorkloadIdentityTokenExchange-Reset", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)

		var (
			oidcCalls      atomic.Int32
			oauthCalls     atomic.Int32
			seenAssertions = map[string]bool{}
			firstAttemptAt time.Time
		)

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/jobs/job-1/oidc/tokens":
				n := oidcCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"token":"retry-jti-%d"}`, n)

			case "/oauth/token":
				body, _ := io.ReadAll(r.Body)
				form, _ := url.ParseQuery(string(body))
				assertion := form.Get("client_assertion")
				if seenAssertions[assertion] {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"jti already consumed"}`))
					return
				}
				seenAssertions[assertion] = true

				call := oauthCalls.Add(1)
				if call == 1 {
					firstAttemptAt = time.Now()
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("RateLimit-WorkloadIdentityTokenExchange-Reset", "1")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded","error_description":"slow down"}`))
					return
				}
				if elapsed := time.Since(firstAttemptAt); elapsed < 900*time.Millisecond {
					t.Errorf("retried after %s, want >= 1s from RateLimit-WorkloadIdentityTokenExchange-Reset", elapsed)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"bkwi_recovered","token_type":"Bearer","expires_in":600}`))
			}
		}))
		defer server.Close()

		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		t.Setenv("BUILDKITE_AGENT_ENDPOINT", server.URL)
		t.Setenv("BUILDKITE_AGENT_ACCESS_TOKEN", "bkaa_tok")
		t.Setenv("BUILDKITE_ORGANIZATION_ID", "org-uuid")

		src, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID: "bkwi_client",
			oauthURL: server.URL + "/oauth/token",
		})
		if err != nil {
			t.Fatal(err)
		}
		src.backoff = 10 * time.Second

		tok, err := src.Token()
		if err != nil {
			t.Fatalf("Token() error = %v", err)
		}
		if tok.AccessToken != "bkwi_recovered" {
			t.Errorf("AccessToken = %q, want bkwi_recovered", tok.AccessToken)
		}
		if oidcCalls.Load() != 2 || oauthCalls.Load() != 2 {
			t.Errorf("calls = (%d oidc, %d oauth), want (2, 2)", oidcCalls.Load(), oauthCalls.Load())
		}
	})

	t.Run("refusal statuses are classified as non-retryable", func(t *testing.T) {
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

	t.Run("OAuth refusal fails immediately without retrying or misclassifying resource existence", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)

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

		src, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID:      "bkwi_client",
			oidcTokenFile: tokenFile,
			oauthURL:      server.URL + "/oauth/token",
		})
		if err != nil {
			t.Fatal(err)
		}
		src.backoff = time.Millisecond

		client := NewClient(&clientConfig{
			org:         "acme",
			tokenSource: oauth2.ReuseTokenSourceWithExpiry(nil, src, workloadIdentityTokenExpiryBuffer),
			graphqlURL:  server.URL + "/graphql",
			restURL:     server.URL,
			maxRetries:  3,
		})
		client.restRetry.RetryWaitMin = time.Millisecond
		client.restRetry.RetryWaitMax = time.Millisecond
		client.graphqlRetry.RetryWaitMin = time.Millisecond
		client.graphqlRetry.RetryWaitMax = time.Millisecond

		restErr := client.makeRequest(t.Context(), http.MethodGet, "/v2/organizations/acme/clusters", nil, nil)
		if restErr == nil {
			t.Fatal("REST request succeeded, want refusal error")
		}
		if oauthCalls.Load() != 1 {
			t.Errorf("oauthCalls after REST = %d, want 1", oauthCalls.Load())
		}
		if !strings.Contains(restErr.Error(), "Workload identity not found") {
			t.Errorf("REST error = %q, want error_description included", restErr)
		}
		if strings.Contains(restErr.Error(), "bkwi_must_stay_hidden") {
			t.Errorf("REST error leaked hidden field: %q", restErr)
		}
		if isResourceNotFoundError(restErr) {
			t.Errorf("isResourceNotFoundError(restErr) = true, want false for auth failure: %v", restErr)
		}

		var gqlQuery struct {
			Organization struct{ ID graphql.ID } `graphql:"organization(slug: $slug)"`
		}
		gqlErr := client.graphql.Query(t.Context(), &gqlQuery, map[string]any{"slug": "acme"})
		if gqlErr == nil {
			t.Fatal("GraphQL request succeeded, want refusal error")
		}
		if oauthCalls.Load() != 2 {
			t.Errorf("oauthCalls after GraphQL = %d, want 2 (1 per call, no retries)", oauthCalls.Load())
		}
		if isResourceNotFoundError(gqlErr) {
			t.Errorf("isResourceNotFoundError(gqlErr) = true, want false so auth 404 never drops state: %v", gqlErr)
		}
	})

	t.Run("Agent OIDC refusal fails without retrying and malformed 200 omits token", func(t *testing.T) {
		clearWorkloadIdentityEnv(t)

		var oidcCalls atomic.Int32
		refusalServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			oidcCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"OIDC audience is not allowed","token":"secret-jwt-value"}`))
		}))
		defer refusalServer.Close()

		t.Setenv("BUILDKITE_JOB_ID", "job-1")
		t.Setenv("BUILDKITE_AGENT_ENDPOINT", refusalServer.URL)
		t.Setenv("BUILDKITE_AGENT_ACCESS_TOKEN", "bkaa_tok")
		t.Setenv("BUILDKITE_ORGANIZATION_ID", "org-uuid")

		src, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID: "bkwi_client",
			oauthURL: refusalServer.URL + "/oauth/token",
		})
		if err != nil {
			t.Fatal(err)
		}
		src.backoff = time.Millisecond

		_, err = src.Token()
		if err == nil {
			t.Fatal("Token() = nil, want refusal error")
		}
		if oidcCalls.Load() != 1 {
			t.Errorf("oidcCalls = %d, want 1", oidcCalls.Load())
		}
		if !strings.Contains(err.Error(), "OIDC audience is not allowed") {
			t.Errorf("err = %q, want message included", err)
		}
		if strings.Contains(err.Error(), "secret-jwt-value") {
			t.Errorf("err leaked token field: %q", err)
		}

		malformedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"bkwi_partial_secret_leak"`))
		}))
		defer malformedServer.Close()

		tokenFile := filepath.Join(t.TempDir(), "oidc.jwt")
		if err := os.WriteFile(tokenFile, []byte("static-jwt\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		malformedSrc, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID:      "bkwi_client",
			oidcTokenFile: tokenFile,
			oauthURL:      malformedServer.URL + "/oauth/token",
		})
		if err != nil {
			t.Fatal(err)
		}
		malformedSrc.backoff = time.Millisecond
		malformedSrc.maxAttempts = 2

		_, err = malformedSrc.Token()
		if err == nil {
			t.Fatal("Token() on malformed JSON = nil, want error")
		}
		if strings.Contains(err.Error(), "bkwi_partial_secret_leak") {
			t.Errorf("malformed 200 error leaked partial secret: %q", err)
		}
		if isTransientError(&tokenSourceError{err: errors.New("Cluster creation is currently busy")}) {
			t.Error("isTransientError matched a tokenSourceError")
		}

		emptyFile := filepath.Join(t.TempDir(), "empty.jwt")
		if err := os.WriteFile(emptyFile, []byte("   \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		emptySrc, err := newWorkloadIdentityTokenSource(workloadIdentityAuthConfig{
			clientID:      "bkwi_client",
			oidcTokenFile: emptyFile,
			oauthURL:      malformedServer.URL + "/oauth/token",
		})
		if err != nil {
			t.Fatal(err)
		}
		emptySrc.backoff = 10 * time.Second
		start := time.Now()
		if _, err := emptySrc.Token(); err == nil || !strings.Contains(err.Error(), "is empty") {
			t.Fatalf("empty OIDC file Token() = %v, want empty file error", err)
		}
		if time.Since(start) > time.Second {
			t.Error("empty OIDC file error was retried instead of failing immediately")
		}
	})
}
