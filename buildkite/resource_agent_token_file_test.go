package buildkite

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAgentTokenFileLifecycle(t *testing.T) {
	const apiToken = "fake-api-credential"
	t.Setenv("BUILDKITE_API_TOKEN", apiToken)
	const node = `{"id":"token-id","uuid":"token-uuid","description":"test"}`
	const clusterNode = `{"id":"cluster-token-id","uuid":"cluster-token-uuid","description":"test","cluster":{"id":"cluster-id","uuid":"cluster-uuid"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiToken {
			t.Error("missing environment credential")
		}
		var body struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		var data string
		switch {
		case strings.Contains(body.Query, "clusterAgentTokenCreate"):
			data = `"clusterAgentTokenCreate":{"tokenValue":"fake-cluster-secret","clusterAgentToken":` + clusterNode + `}`
		case strings.Contains(body.Query, "agentTokenCreate"):
			data = `"agentTokenCreate":{"tokenValue":"fake-agent-secret","agentTokenEdge":{"node":` + node + `}}`
		case strings.Contains(body.Query, "agentTokens("):
			data = `"organization":{"cluster":{"agentTokens":{"edges":[{"node":` + clusterNode + `}]}}}`
		case strings.Contains(body.Query, "agentToken("):
			data = `"agentToken":` + node
		case strings.Contains(body.Query, "clusterAgentTokenRevoke"):
			data = `"clusterAgentTokenRevoke":{"deletedClusterAgentTokenId":"cluster-token-id"}`
		case strings.Contains(body.Query, "agentTokenRevoke"):
			data = `"agentTokenRevoke":{"agentToken":` + node + `}`
		default:
			data = `"organization":{"id":"org-id"}`
		}
		fmt.Fprintf(w, `{"data":{%s}}`, data)
	}))
	defer server.Close()

	dir := t.TempDir()
	config := fmt.Sprintf(`
provider "buildkite" {
  organization = "test"
  graphql_url  = %q
  rest_url     = %q
}
resource "buildkite_agent_token" "test" {
  description = "test"
  token_file  = %q
}
resource "buildkite_cluster_agent_token" "test" {
  description = "test"
  cluster_id  = "cluster-id"
  token_file  = %q
}`, server.URL, server.URL, filepath.Join(dir, "agent"), filepath.Join(dir, "cluster"))
	secrets := planExcludesSecrets{apiToken, "fake-agent-secret", "fake-cluster-secret"}
	step := resource.TestStep{
		Config:           config,
		ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{secrets}},
		Check: resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckNoResourceAttr("buildkite_agent_token.test", "token"),
			resource.TestCheckNoResourceAttr("buildkite_cluster_agent_token.test", "token"),
			func(state *terraform.State) error {
				encoded, err := json.Marshal(state)
				if err != nil {
					return err
				}
				for _, secret := range secrets {
					if strings.Contains(string(encoded), secret) {
						return fmt.Errorf("credential persisted in state")
					}
				}
				for _, name := range []string{"agent", "cluster"} {
					data, err := os.ReadFile(filepath.Join(dir, name))
					if err != nil || string(data) != "fake-"+name+"-secret" {
						return fmt.Errorf("incorrect %s token delivery", name)
					}
				}
				return nil
			},
		),
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		Steps:                    []resource.TestStep{step, step}, // Check the next plan with populated prior state too.
	})
}
