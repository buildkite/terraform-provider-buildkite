package buildkite

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestUnitClusterAgentTrustPolicy(t *testing.T) {
	const cluster = "01234567-89ab-cdef-0123-456789abcdef"
	const id = "0190a0f0-0000-7000-8000-000000000002"
	const audience = "urn:buildkite:agent:organization:0190a0f0-0000-7000-8000-000000000003:trust-policy:" + id
	const collection = "/v2/organizations/acme/clusters/" + cluster + "/agent-trust-policies"
	const item = collection + "/" + id
	const name = "buildkite_cluster_agent_trust_policy.ci"
	var mu sync.Mutex
	var policy map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		switch r.Method + " " + r.URL.Path {
		case "POST " + collection, "PATCH " + item:
			// Decoding into the existing map preserves fields omitted by PATCH.
			if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
				t.Error(err)
			}

			if _, ok := policy["oidc_claims"]; ok {
				t.Error("unexpected legacy oidc_claims")
			}

			policy["id"], policy["oidc_audience"] = id, audience
		case "GET " + item:
			if policy == nil {
				http.NotFound(w, r)
				return
			}
		case "DELETE " + item:
			policy = nil
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}

		writeFakeJSON(w, http.StatusOK, policy)
	}))
	defer server.Close()

	config := func(subject, extra string) string {
		return fmt.Sprintf(`
provider "buildkite" {
  organization = "acme"
  api_token = "fake"
  rest_url = %q
  graphql_url = %q
}
resource "buildkite_cluster_agent_trust_policy" "ci" {
  cluster_id = %q
  name = "ci"
  oidc_issuer = "https://issuer.example.com"
  oidc_subject = %q
  %s
}
data "buildkite_cluster_agent_trust_policy" "ci" {
  cluster_id = buildkite_cluster_agent_trust_policy.ci.cluster_id
  id = buildkite_cluster_agent_trust_policy.ci.id
  depends_on = [buildkite_cluster_agent_trust_policy.ci]
}`, server.URL, server.URL+"/graphql", cluster, subject, extra)
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy: func(*terraform.State) error {
			mu.Lock()
			defer mu.Unlock()
			if policy != nil {
				return fmt.Errorf("policy still exists after destroy")
			}

			return nil
		},
		Steps: []resource.TestStep{
			{Config: config(" * * ", `oidc_claim_conditions = "true"`), ExpectError: regexp.MustCompile("literal character")},
			{Config: config("ci:*", ""), ExpectError: regexp.MustCompile("Wildcard subject requires a CEL condition")},
			{Config: config("ci:main", `allowed_queue_ids = ["0190a0f0-0000-7000-8000-000000000004"]`), ExpectError: regexp.MustCompile("Conflicting queue access")},
			{
				Config: config("ci:*", `
  oidc_claim_conditions = "claims.environment == \"prod\""
  permissions = ["run_jobs", "read_metrics"]
  allowed_ip_addresses = "192.0.2.0/24"
  allow_all_queues = false
  allowed_queue_ids = ["0190a0f0-0000-7000-8000-000000000004"]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "oidc_audience", audience),
					resource.TestCheckResourceAttr("data."+name, "oidc_claim_conditions", `claims.environment == "prod"`),
					resource.TestCheckResourceAttr("data."+name, "allowed_queue_ids.#", "1"),
				),
			},
			{ResourceName: name, ImportState: true, ImportStateId: cluster + "/" + id, ImportStateVerify: true},
			{
				Config:           config("ci:main", `enabled = false`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate)}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data."+name, "enabled", "false"),
					resource.TestCheckResourceAttr(name, "allow_all_queues", "true"),
					resource.TestCheckResourceAttr(name, "allowed_queue_ids.#", "0"),
					resource.TestCheckResourceAttr(name, "permissions.#", "0"),
					resource.TestCheckNoResourceAttr(name, "allowed_ip_addresses"),
					resource.TestCheckNoResourceAttr(name, "oidc_claim_conditions"),
				),
			},
		},
	})
}
