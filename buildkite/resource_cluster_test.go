package buildkite

import (
	"context"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestAccBuildkiteClusterResource(t *testing.T) {
	t.Parallel()
	basic := func(name string) string {
		return fmt.Sprintf(`
		provider "buildkite" {
			timeouts = {
				create = "60s"
				read = "60s"
				update = "60s"
				delete = "60s"
			}
		}

		resource "buildkite_cluster" "foo" {
			name = "%s_test_cluster"
		}
		`, name)
	}

	complex := func(fields ...string) string {
		return fmt.Sprintf(`
		provider "buildkite" {
			timeouts = {
				create = "60s"
				read = "60s"
				update = "60s"
				delete = "60s"
			}
		}

		resource "buildkite_cluster" "foo" {
			name = "%s_test_cluster"
			description = "Just another Buildkite cluster"
			emoji = "%s"
			color = "%s"
		}
		`, fields[0], fields[1], fields[2])
	}

	t.Run("Creates a Cluster with basic settings", func(t *testing.T) {
		var c clusterResourceModel
		randName := testAccResourceName()
		check := resource.ComposeAggregateTestCheckFunc(
			testAccCheckClusterExists("buildkite_cluster.foo", &c),
			testAccCheckClusterRemoteValues(&c, fmt.Sprintf("%s_test_cluster", randName)),
			resource.TestCheckResourceAttr("buildkite_cluster.foo", "name", fmt.Sprintf("%s_test_cluster", randName)),
			resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "id"),
			resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "uuid"),
			resource.TestCheckResourceAttr("buildkite_cluster.foo", "hosted_git_mirror_enabled", "true"),
		)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckClusterDestroy,
			Steps: []resource.TestStep{
				{
					Config: basic(randName),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
					},
					Check: check,
				},
			},
		})
	})

	t.Run("Creates a Cluster with complex settings", func(t *testing.T) {
		var c clusterResourceModel
		randName := testAccResourceName()
		check := resource.ComposeAggregateTestCheckFunc(
			testAccCheckClusterExists("buildkite_cluster.foo", &c),
			testAccCheckClusterRemoteValues(&c, fmt.Sprintf("%s_test_cluster", randName)),
			resource.TestCheckResourceAttr("buildkite_cluster.foo", "name", fmt.Sprintf("%s_test_cluster", randName)),
			resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "id"),
			resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "uuid"),
		)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckClusterDestroy,
			Steps: []resource.TestStep{
				{
					Config: complex(randName, ":triple-green-shell:", "#6932f9"),
					Check:  check,
				},
			},
		})
	})

	t.Run("Updates a Cluster using complex settings", func(t *testing.T) {
		var c clusterResourceModel
		randName := testAccResourceName()
		randNameUpdated := testAccResourceName()
		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckClusterDestroy,
			Steps: []resource.TestStep{
				{
					Config: complex(randName, ":one-does-not-simply:", "#BADA55"),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckClusterExists("buildkite_cluster.foo", &c),
						testAccCheckClusterRemoteValues(&c, fmt.Sprintf("%s_test_cluster", randName)),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "name", fmt.Sprintf("%s_test_cluster", randName)),
						resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "id"),
						resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "uuid"),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "emoji", ":one-does-not-simply:"),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "color", "#BADA55"),
					),
				},
				{
					Config: complex(randNameUpdated, ":terraform:", "#b31625"),
					Check: resource.ComposeAggregateTestCheckFunc(
						testAccCheckClusterExists("buildkite_cluster.foo", &c),
						testAccCheckClusterRemoteValues(&c, fmt.Sprintf("%s_test_cluster", randNameUpdated)),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "name", fmt.Sprintf("%s_test_cluster", randNameUpdated)),
						resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "id"),
						resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "uuid"),
						resource.TestCheckResourceAttrSet("buildkite_cluster.foo", "description"),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "emoji", ":terraform:"),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "color", "#b31625"),
					),
				},
				{
					// the API reads a cleared emoji and color back as null, so the next plan is empty
					Config: complex(randNameUpdated, "", ""),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "emoji", ""),
						resource.TestCheckResourceAttr("buildkite_cluster.foo", "color", ""),
					),
				},
			},
		})
	})

	t.Run("Imports a Cluster", func(t *testing.T) {
		var c clusterResourceModel
		randName := testAccResourceName()
		check := resource.ComposeAggregateTestCheckFunc(
			testAccCheckClusterExists("buildkite_cluster.foo", &c),
			resource.TestCheckResourceAttr("buildkite_cluster.foo", "name", fmt.Sprintf("%s_test_cluster", randName)),
		)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckClusterDestroy,
			Steps: []resource.TestStep{
				{
					Config: basic(randName),
					Check:  check,
				},
				{
					ResourceName:      "buildkite_cluster.foo",
					ImportState:       true,
					ImportStateVerify: true,
				},
			},
		})
	})
}

// TestAccBuildkiteClusterAgentTracingService needs an organization with agent tracing enabled. It makes
// its own eligible service: an enabled OpenTelemetry tracing service covering all pipelines and branches.
func TestAccBuildkiteClusterAgentTracingService(t *testing.T) {
	randName := testAccResourceName()
	config := func(attribute string) string {
		return fmt.Sprintf(`
		provider "buildkite" {
			timeouts = {
				create = "60s"
				read = "60s"
				update = "60s"
				delete = "60s"
			}
		}

		resource "buildkite_notification_service" "otel" {
			provider_type = "open_telemetry_tracing"
			description   = "%[1]s-agent-tracing"

			open_telemetry_tracing = {
				endpoint = "https://otel.example.com/%[1]s"
			}
		}

		resource "buildkite_cluster" "foo" {
			name = "%[1]s_test_cluster"
			%[2]s
		}
		`, randName, attribute)
	}

	const name = "buildkite_cluster.foo"
	selected := "agent_tracing_service_uuid = buildkite_notification_service.otel.id"
	cleared := `agent_tracing_service_uuid = ""`

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy: func(s *terraform.State) error {
			if err := testAccCheckClusterDestroy(s); err != nil {
				return err
			}
			return testAccCheckNotificationServiceDestroy(s)
		},
		Steps: []resource.TestStep{
			{
				Config: config(selected + "\nhosted_git_mirror_enabled = true"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "hosted_git_mirror_enabled", "true"),
					resource.TestCheckResourceAttrPair(name, "agent_tracing_service_uuid", "buildkite_notification_service.otel", "id"),
					testAccCheckClusterAgentTracingService(name, "buildkite_notification_service.otel"),
				),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// removing the attribute keeps the selection
				Config: config(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPair(name, "agent_tracing_service_uuid", "buildkite_notification_service.otel", "id"),
					testAccCheckClusterAgentTracingService(name, "buildkite_notification_service.otel"),
				),
			},
			{
				Config: config(cleared),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "agent_tracing_service_uuid", ""),
					testAccCheckClusterAgentTracingService(name, ""),
				),
			},
			{
				// removing the attribute after clearing plans nothing
				Config: config(""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: testAccCheckClusterAgentTracingService(name, ""),
			},
		},
	})
}

// TestAccBuildkiteClusterHostedCacheSettings needs an organization with hosted agents, since the API only
// changes the settings on a cluster with a hosted queue
func TestAccBuildkiteClusterHostedCacheSettings(t *testing.T) {
	randName := testAccResourceName()
	config := func(queue, attributes string) string {
		return fmt.Sprintf(`
		provider "buildkite" {
			timeouts = {
				create = "60s"
				read = "60s"
				update = "60s"
				delete = "60s"
			}
		}

		resource "buildkite_cluster" "foo" {
			name = "%[1]s_test_cluster"
			%[3]s
		}

		%[2]s
		`, randName, queue, attributes)
	}

	const name = "buildkite_cluster.foo"
	hostedQueue := `
		resource "buildkite_cluster_queue" "hosted" {
			cluster_id = buildkite_cluster.foo.id
			key        = "${buildkite_cluster.foo.name}-hosted"

			hosted_agents = {
				linux = {
					agent_image_ref = "buildkite/agent:latest"
				}
				instance_shape = "LINUX_AMD64_2X4"
			}
		}
	`
	settings := "hosted_git_mirror_enabled = true\nhosted_container_cache_enabled = false"

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy:             testAccCheckClusterDestroy,
		Steps: []resource.TestStep{
			{
				// Opt out before there is a hosted queue to apply the preference to.
				Config: config("", "hosted_git_mirror_enabled = false\nhosted_container_cache_enabled = false"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "hosted_git_mirror_enabled", "false"),
					resource.TestCheckResourceAttr(name, "hosted_container_cache_enabled", "false"),
				),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config:      config("", settings),
				ExpectError: regexp.MustCompile(`(?s)status: 422.*at least one hosted queue`),
			},
			{
				Config: config(hostedQueue, "hosted_git_mirror_enabled = false"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.TestCheckResourceAttr(name, "hosted_git_mirror_enabled", "false"),
			},
			{
				// the first hosted queue enabled the container cache, which this turns back off
				Config: config(hostedQueue, settings),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "hosted_git_mirror_enabled", "true"),
					resource.TestCheckResourceAttr(name, "hosted_container_cache_enabled", "false"),
				),
			},
			{
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// testAccCheckClusterAgentTracingService checks the selection the API reports for a cluster: the id of the
// service resource named, or none when service is ""
func testAccCheckClusterAgentTracingService(cluster, service string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		want := ""
		if service != "" {
			rs, ok := s.RootModule().Resources[service]
			if !ok {
				return fmt.Errorf("Not found in state: %s", service)
			}
			want = rs.Primary.Attributes["id"]
		}

		rs, ok := s.RootModule().Resources[cluster]
		if !ok {
			return fmt.Errorf("Not found in state: %s", cluster)
		}
		r, err := getNode(context.Background(), genqlientGraphql, rs.Primary.ID)
		if err != nil {
			return err
		}
		clusterNode, ok := r.GetNode().(*getNodeNodeCluster)
		if !ok || clusterNode == nil {
			return fmt.Errorf("Cluster not found: %s", rs.Primary.ID)
		}

		got := ""
		if clusterNode.AgentTracingServiceUuid != nil {
			got = *clusterNode.AgentTracingServiceUuid
		}
		if got != want {
			return fmt.Errorf("the API reports agent tracing service %q, want %q", got, want)
		}
		return nil
	}
}

func testAccCheckClusterExists(name string, c *clusterResourceModel) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]

		if !ok {
			return fmt.Errorf("Not found in state: %s", name)
		}

		if rs.Primary.ID == "" {
			return fmt.Errorf("No ID is set in state")
		}
		r, err := getNode(context.Background(), genqlientGraphql, rs.Primary.ID)
		if err != nil {
			return err
		}

		if clusterNode, ok := r.GetNode().(*getNodeNodeCluster); ok {
			if clusterNode == nil {
				return fmt.Errorf("Cluster not found: nil response")
			}
			updateClusterResourceState(c, *clusterNode)
		}
		return nil
	}
}

func testAccCheckClusterRemoteValues(c *clusterResourceModel, name string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		if c.Name.ValueString() != name {
			return fmt.Errorf("unexpected name: %s, wanted: %s", c.Name, name)
		}
		return nil
	}
}

func testAccCheckClusterDestroy(s *terraform.State) error {
	for _, rs := range s.RootModule().Resources {
		if rs.Type != "buildkite_cluster" {
			continue
		}
	}
	return nil
}
