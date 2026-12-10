package buildkite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

func testAccCheckPipelineDestroy(s *terraform.State) error {
	orgSlug := os.Getenv("BUILDKITE_ORGANIZATION_SLUG")
	if orgSlug == "" {
		return fmt.Errorf("BUILDKITE_ORGANIZATION_SLUG environment variable is not set")
	}

	for _, rs := range s.RootModule().Resources {
		if rs.Type != "buildkite_pipeline" {
			continue
		}

		log.Printf("[DEBUG] Checking pipeline resource: %s (ID: %s)", rs.Primary.Attributes["name"], rs.Primary.ID)

		pipelineSlug := rs.Primary.Attributes["slug"]
		if pipelineSlug == "" {
			pipelineName := rs.Primary.Attributes["name"]
			if pipelineName == "" {
				log.Printf("[WARN] Pipeline resource has no name, skipping")
				continue
			}
			pipelineSlug = fmt.Sprintf("%s/%s", orgSlug, strings.ToLower(pipelineName))
		} else if !strings.Contains(pipelineSlug, "/") {
			// If the slug doesn't contain a '/', prepend the organization slug
			pipelineSlug = fmt.Sprintf("%s/%s", orgSlug, pipelineSlug)
		}

		log.Printf("[DEBUG] Checking pipeline with slug: %s", pipelineSlug)
		resp, err := getPipeline(context.Background(), genqlientGraphql, pipelineSlug)
		if err != nil {
			if isResourceNotFoundError(err) {
				log.Printf("[DEBUG] Pipeline not found (expected): %s", pipelineSlug)
				continue
			}
			log.Printf("[ERROR] Error checking pipeline %s: %v", pipelineSlug, err)
			return fmt.Errorf("error checking if pipeline exists: %v", err)
		}

		if resp.Pipeline.Id != "" {
			log.Printf("[ERROR] Pipeline still exists: %s (ID: %s)", pipelineSlug, resp.Pipeline.Id)
			return fmt.Errorf("pipeline still exists: %s", pipelineSlug)
		}
	}

	return nil
}

func TestPipelineCommentCommandWordValidation(t *testing.T) {
	ctx := context.Background()
	s := resourceSchema(ctx, t, &pipelineResource{})
	server, err := protoV6ProviderFactories()["buildkite"]()
	if err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{"issue_comment_command_word", "review_comment_command_word"} {
		for _, mode := range []string{"exact", "contains"} {
			for _, test := range []struct {
				name    string
				value   any
				invalid bool
			}{
				{name: "default command", value: "/bk"},
				{name: "custom command", value: "/build"},
				{name: "hyphenated command", value: "/bot-review"},
				{name: "omitted", value: nil},
				{name: "unknown", value: tftypes.UnknownValue},
				{name: "multiple words", value: "/bk review", invalid: true},
				{name: "leading space", value: " /bk", invalid: true},
				{name: "trailing space", value: "/bk ", invalid: true},
				{name: "tab", value: "/bk\treview", invalid: true},
				{name: "newline", value: "/bk\nreview", invalid: true},
				{name: "vertical tab", value: "/bk\vreview", invalid: true},
				{name: "leading NUL", value: "\x00/bk", invalid: true},
				{name: "trailing NUL", value: "/bk\x00", invalid: true},
				{name: "nonbreaking space only", value: "\u00a0", invalid: true},
				{name: "nonbreaking space separator", value: "/bk\u00a0review", invalid: true},
				{name: "empty", value: "", invalid: true},
				{name: "whitespace only", value: " \t\n", invalid: true},
			} {
				t.Run(field+"/"+mode+"/"+test.name, func(t *testing.T) {
					settings := nullObjectWith(ctx, t, s.Attributes["provider_settings"].GetType(), map[string]tftypes.Value{
						field: tftypes.NewValue(tftypes.String, test.value),
						strings.Replace(field, "command_word", "match_mode", 1): tftypes.NewValue(tftypes.String, mode),
					})
					raw := nullObjectWith(ctx, t, s.Type(), map[string]tftypes.Value{
						"name":              tftypes.NewValue(tftypes.String, "test"),
						"repository":        tftypes.NewValue(tftypes.String, "https://github.com/acme/test.git"),
						"provider_settings": settings,
					})
					config, err := tfprotov6.NewDynamicValue(raw.Type(), raw)
					if err != nil {
						t.Fatal(err)
					}
					response, err := server.ValidateResourceConfig(ctx, &tfprotov6.ValidateResourceConfigRequest{
						TypeName: "buildkite_pipeline", Config: &config,
					})
					if err != nil {
						t.Fatal(err)
					}
					var hasError bool
					for _, diagnostic := range response.Diagnostics {
						if diagnostic.Severity == tfprotov6.DiagnosticSeverityError {
							hasError = true
							if !strings.Contains(diagnostic.Detail, "single word") {
								t.Errorf("unexpected diagnostic: %s", diagnostic.Detail)
							}
						}
					}
					if hasError != test.invalid {
						t.Fatalf("invalid = %t, want %t; diagnostics: %v", hasError, test.invalid, response.Diagnostics)
					}
				})
			}
		}
	}
}

func TestPipelineExtraSettingsUseStepKeyAsCommitStatusJSON(t *testing.T) {
	enabled := true

	payload, err := json.Marshal(PipelineExtraSettings{
		UseStepKeyAsCommitStatus: &enabled,
	})
	if err != nil {
		t.Fatalf("failed to marshal provider settings: %v", err)
	}

	if !strings.Contains(string(payload), `"use_step_key_as_commit_status":true`) {
		t.Fatalf("expected use_step_key_as_commit_status in payload, got %s", payload)
	}

	payload, err = json.Marshal(PipelineExtraSettings{})
	if err != nil {
		t.Fatalf("failed to marshal empty provider settings: %v", err)
	}

	if strings.Contains(string(payload), "use_step_key_as_commit_status") {
		t.Fatalf("expected use_step_key_as_commit_status to be omitted from empty payload, got %s", payload)
	}
}

func TestPipelineExtraSettingsBuildIssuesJSON(t *testing.T) {
	enabled := true

	payload, err := json.Marshal(PipelineExtraSettings{BuildIssues: &enabled})
	if err != nil {
		t.Fatalf("failed to marshal provider settings: %v", err)
	}

	if !strings.Contains(string(payload), `"build_issues":true`) {
		t.Fatalf("expected build_issues in payload, got %s", payload)
	}
}

func TestUpdatePipelineResourceExtraInfoUseStepKeyAsCommitStatus(t *testing.T) {
	enabled := true
	extraInfo := PipelineExtraInfo{}
	extraInfo.Provider.Settings.UseStepKeyAsCommitStatus = &enabled

	state := pipelineResourceModel{}
	updatePipelineResourceExtraInfo(&state, &extraInfo)

	if state.ProviderSettings == nil {
		t.Fatal("expected provider settings to be set")
	}

	if !state.ProviderSettings.UseStepKeyAsCommitStatus.ValueBool() {
		t.Fatal("expected use_step_key_as_commit_status to be true")
	}
}

func TestUpdatePipelineResourceExtraInfoBuildIssues(t *testing.T) {
	disabled := false
	extraInfo := PipelineExtraInfo{}
	extraInfo.Provider.Settings.BuildIssues = &disabled

	state := pipelineResourceModel{}
	updatePipelineResourceExtraInfo(&state, &extraInfo)

	if state.ProviderSettings == nil {
		t.Fatal("expected provider settings to be set")
	}
	if state.ProviderSettings.BuildIssues.IsNull() || state.ProviderSettings.BuildIssues.ValueBool() {
		t.Fatal("expected build_issues to be false")
	}
}

func TestUpdatePipelineResourceExtraInfoMatchModes(t *testing.T) {
	empty, contains := "", "contains"
	extraInfo := PipelineExtraInfo{}
	extraInfo.Provider.Settings.IssueCommentMatchMode = &empty
	extraInfo.Provider.Settings.ReviewCommentMatchMode = &contains

	state := pipelineResourceModel{}
	updatePipelineResourceExtraInfo(&state, &extraInfo)

	// the REST API returns "" for an unset match mode while GraphQL returns null
	if !state.ProviderSettings.IssueCommentMatchMode.IsNull() {
		t.Fatalf("issue_comment_match_mode: expected null, got %q", state.ProviderSettings.IssueCommentMatchMode.ValueString())
	}
	if state.ProviderSettings.ReviewCommentMatchMode.ValueString() != "contains" {
		t.Fatalf("review_comment_match_mode: expected \"contains\", got %q", state.ProviderSettings.ReviewCommentMatchMode.ValueString())
	}
}

func TestMapProviderSettingsFromGraphQLGitHub(t *testing.T) {
	triggerMode := "code"
	enabled := true
	disabled := false
	matchMode := CommandWordMatchModeExact

	repo := RepositoryProviderSettingsFields{
		Provider: &RepositoryProviderSettingsFieldsProviderRepositoryProviderGithub{
			Settings: RepositoryProviderSettingsFieldsProviderRepositoryProviderGithubSettingsRepositoryProviderGitHubSettings{
				TriggerMode:                                   &triggerMode,
				BuildIssues:                                   &enabled,
				BuildPullRequests:                             &enabled,
				BuildBranches:                                 &disabled,
				IssueCommentMatchMode:                         &matchMode,
				BuildPullRequestReviewCommentCreated:          &enabled,
				ReviewCommentMatchMode:                        &matchMode,
				BuildPullRequestDequeued:                      &enabled,
				BuildPullRequestReopened:                      &enabled,
				BuildPullRequestStacks:                        &enabled,
				GithubWorkflowAccessTokensEnabled:             &enabled,
				SkipBuildsForClosedPullRequests:               &enabled,
				PreventCustomStatusesFromUsingBuildkitePrefix: &enabled,
				UseStepKeyAsCommitStatus:                      &enabled,
			},
		},
	}

	got := mapProviderSettingsFromGraphQL(repo)
	if got == nil {
		t.Fatal("expected provider settings to be mapped, got nil")
	}
	if got.TriggerMode.ValueString() != "code" {
		t.Fatalf("trigger_mode: expected \"code\", got %q", got.TriggerMode.ValueString())
	}
	if !got.BuildPullRequests.ValueBool() {
		t.Fatal("build_pull_requests: expected true")
	}
	if !got.BuildIssues.ValueBool() {
		t.Fatal("build_issues: expected true")
	}
	if got.BuildBranches.ValueBool() {
		t.Fatal("build_branches: expected false")
	}
	// CommandWordMatchMode enum (EXACT) must be lowercased to match the schema validator.
	if got.IssueCommentMatchMode.ValueString() != "exact" {
		t.Fatalf("issue_comment_match_mode: expected \"exact\", got %q", got.IssueCommentMatchMode.ValueString())
	}
	if got.ReviewCommentMatchMode.ValueString() != "exact" {
		t.Fatalf("review_comment_match_mode: expected \"exact\", got %q", got.ReviewCommentMatchMode.ValueString())
	}
	if !got.BuildPullRequestReviewCommentCreated.ValueBool() {
		t.Fatal("build_pull_request_review_comment_created: expected true")
	}
	if !got.BuildPullRequestDequeued.ValueBool() {
		t.Fatal("build_pull_request_dequeued: expected true")
	}
	if !got.BuildPullRequestReopened.ValueBool() {
		t.Fatal("build_pull_request_reopened: expected true")
	}
	if !got.BuildPullRequestStacks.ValueBool() {
		t.Fatal("build_pull_request_stacks: expected true")
	}
	if !got.GithubWorkflowAccessTokensEnabled.ValueBool() {
		t.Fatal("github_workflow_access_tokens_enabled: expected true")
	}
	if !got.SkipBuildsForClosedPullRequests.ValueBool() {
		t.Fatal("skip_builds_for_closed_pull_requests: expected true")
	}
	if !got.PreventCustomStatusesBuildkitePrefix.ValueBool() {
		t.Fatal("prevent_custom_statuses_from_using_buildkite_prefix: expected true")
	}
	// use_step_key_as_commit_status is now exposed via GraphQL and mapped directly.
	if !got.UseStepKeyAsCommitStatus.ValueBool() {
		t.Fatal("use_step_key_as_commit_status: expected true")
	}
}

// GitLab Enterprise (and Community) are distinct RepositoryProvider union members that expose the
// same RepositoryProviderGitlabSettings as plain GitLab. Regression guard: they must be mapped, not
// fall through to the nil default (which would skip provider_settings refresh and miss drift).
func TestMapProviderSettingsFromGraphQLGitlabEnterprise(t *testing.T) {
	cond := "build.branch == 'main'"
	enabled := true

	repo := RepositoryProviderSettingsFields{
		Provider: &RepositoryProviderSettingsFieldsProviderRepositoryProviderGitlabEnterprise{
			Settings: RepositoryProviderSettingsFieldsProviderRepositoryProviderGitlabEnterpriseSettingsRepositoryProviderGitlabSettings{
				FilterCondition: &cond,
				FilterEnabled:   &enabled,
			},
		},
	}

	got := mapProviderSettingsFromGraphQL(repo)
	if got == nil {
		t.Fatal("expected GitLab Enterprise provider settings to be mapped, got nil")
	}
	if got.FilterCondition.ValueString() != cond {
		t.Fatalf("filter_condition: expected %q, got %q", cond, got.FilterCondition.ValueString())
	}
	if !got.FilterEnabled.ValueBool() {
		t.Fatal("filter_enabled: expected true")
	}
}

func TestMapProviderSettingsFromGraphQLCursorOrigin(t *testing.T) {
	cond := `build.branch == "main"`
	enabled := true
	disabled := false

	repo := RepositoryProviderSettingsFields{
		Provider: &RepositoryProviderSettingsFieldsProviderRepositoryProviderCursorOrigin{
			Settings: RepositoryProviderSettingsFieldsProviderRepositoryProviderCursorOriginSettings{
				BuildBranches:       &enabled,
				BuildPullRequests:   &enabled,
				BuildTags:           &disabled,
				FilterCondition:     &cond,
				FilterEnabled:       &enabled,
				PublishCommitStatus: &disabled,
			},
		},
	}

	got := mapProviderSettingsFromGraphQL(repo)
	if got == nil {
		t.Fatal("expected Cursor Origin provider settings to be mapped, got nil")
	}
	if !got.BuildBranches.ValueBool() {
		t.Fatal("build_branches: expected true")
	}
	if !got.BuildPullRequests.ValueBool() {
		t.Fatal("build_pull_requests: expected true")
	}
	if got.BuildTags.IsNull() || got.BuildTags.ValueBool() {
		t.Fatal("build_tags: expected false, got null or true")
	}
	if got.FilterCondition.ValueString() != cond {
		t.Fatalf("filter_condition: expected %q, got %q", cond, got.FilterCondition.ValueString())
	}
	if !got.FilterEnabled.ValueBool() {
		t.Fatal("filter_enabled: expected true")
	}
	if got.PublishCommitStatus.IsNull() || got.PublishCommitStatus.ValueBool() {
		t.Fatal("publish_commit_status: expected false, got null or true")
	}
}

// testAccImportIDFromAttributes builds an import ID by joining attributes of resources in state with "/", each given as "<resource address>", "<attribute>"
func testAccImportIDFromAttributes(addressesAndAttributes ...string) resource.ImportStateIdFunc {
	return func(s *terraform.State) (string, error) {
		var parts []string
		for i := 0; i+1 < len(addressesAndAttributes); i += 2 {
			rs, ok := s.RootModule().Resources[addressesAndAttributes[i]]
			if !ok {
				return "", fmt.Errorf("Not found in state: %s", addressesAndAttributes[i])
			}
			parts = append(parts, rs.Primary.Attributes[addressesAndAttributes[i+1]])
		}
		return strings.Join(parts, "/"), nil
	}
}

func testAccCheckPipelineDestroyFunc(s *terraform.State) error {
	return testAccCheckPipelineDestroy(s)
}

func TestAccNonAdminPipeline(t *testing.T) {
	pipelineName := testAccResourceName() + "-nonadmin"
	config := func(description string) string {
		return testAccPipelineConfigWithTeam(pipelineName, description) + `
			data "buildkite_pipeline" "pipeline" {
				slug = buildkite_pipeline.pipeline.slug
				depends_on = [buildkite_pipeline.pipeline]
			}

			data "buildkite_pipelines" "matching" {
				search = buildkite_pipeline.pipeline.name
				depends_on = [buildkite_pipeline.pipeline]
			}

			data "buildkite_team" "by_id" {
				id = data.buildkite_team.nonadmin.id
			}

			data "buildkite_teams" "teams" {}
		`
	}
	check := func(description string) resource.TestCheckFunc {
		return resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "description", description),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PRIVATE"),
			resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "default_team_id", "data.buildkite_team.nonadmin", "id"),
			resource.TestCheckResourceAttrPair("data.buildkite_pipeline.pipeline", "id", "buildkite_pipeline.pipeline", "id"),
			resource.TestCheckResourceAttrPair("data.buildkite_pipeline.pipeline", "uuid", "buildkite_pipeline.pipeline", "uuid"),
			resource.TestCheckResourceAttr("data.buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("data.buildkite_pipeline.pipeline", "description", description),
			resource.TestCheckResourceAttr("data.buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
			resource.TestCheckResourceAttr("data.buildkite_pipeline.pipeline", "visibility", "PRIVATE"),
			resource.TestCheckResourceAttr("data.buildkite_pipelines.matching", "total", "1"),
			resource.TestCheckResourceAttrPair("data.buildkite_pipelines.matching", "pipelines.0.id", "buildkite_pipeline.pipeline", "id"),
			resource.TestCheckResourceAttr("data.buildkite_pipelines.matching", "pipelines.0.description", description),
			resource.TestCheckResourceAttrPair("data.buildkite_team.by_id", "id", "data.buildkite_team.nonadmin", "id"),
			resource.TestCheckResourceAttrPair("data.buildkite_team.by_id", "slug", "data.buildkite_team.nonadmin", "slug"),
			func(s *terraform.State) error {
				team := s.RootModule().Resources["data.buildkite_team.nonadmin"]
				values := map[string]string{}
				for _, attr := range []string{"id", "uuid", "name", "slug", "members_can_create_pipelines", "members_can_create_suites", "members_can_create_registries", "members_can_destroy_registries", "members_can_destroy_packages"} {
					values[attr] = team.Primary.Attributes[attr]
				}
				return resource.TestCheckTypeSetElemNestedAttrs("data.buildkite_teams.teams", "teams.*", values)(s)
			},
			func(s *terraform.State) error {
				pipeline := s.RootModule().Resources["buildkite_pipeline.pipeline"]
				remote, err := getPipeline(context.Background(), genqlientGraphql,
					fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipeline.Primary.Attributes["slug"]))
				if err != nil {
					return err
				}
				if remote.Pipeline.Id != pipeline.Primary.ID || remote.Pipeline.Name != pipelineName || remote.Pipeline.Description != description || remote.Pipeline.Visibility != PipelineVisibilityPrivate {
					return fmt.Errorf("remote pipeline does not match the expected ID, name, description, and private visibility")
				}
				teamID := s.RootModule().Resources["data.buildkite_team.nonadmin"].Primary.ID
				for _, edge := range remote.Pipeline.Teams.Edges {
					if edge.Node.Team.Id == teamID && edge.Node.AccessLevel == PipelineAccessLevelsManageBuildAndRead {
						return nil
					}
				}
				return fmt.Errorf("remote pipeline is missing its initial team with MANAGE_BUILD_AND_READ access")
			},
		)
	}

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccNonAdminPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy:             testAccCheckPipelineDestroy,
		Steps: []resource.TestStep{
			{
				Config: config("Created with a team"),
				Check:  check("Created with a team"),
			},
			{
				Config: config("Updated without losing team access"),
				Check:  check("Updated without losing team access"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				ResourceName:      "buildkite_pipeline.pipeline",
				ImportState:       true,
				ImportStateIdFunc: testAccImportIDFromAttributes("buildkite_pipeline.pipeline", "slug"),
				ImportStateVerify: true,
				// The default team is a Terraform-only choice, and import reads
				// repository settings even when they were not managed before.
				ImportStateVerifyIgnore: []string{"default_team_id", "provider_settings"},
			},
		},
	})
}

func TestAccNonAdminPipelineTemplate(t *testing.T) {
	const address = "buildkite_pipeline.pipeline"
	const explicitSteps = "steps:\n  - block: Template acceptance control"
	pipelineName := testAccResourceName() + "-nonadmin-template"
	teamSlug := os.Getenv("BUILDKITE_NONADMIN_TEAM_SLUG")
	if teamSlug == "" {
		teamSlug = "everyone"
	}
	fixtureConfig := fmt.Sprintf(`
		data "buildkite_team" "nonadmin" {
			slug = %q
		}
		data "buildkite_pipeline_template" "by_name" {
			name = %q
		}
		data "buildkite_pipeline_template" "by_id" {
			id = %q
		}
	`, teamSlug, testAccFixtureTemplateName, testAccFixtureTemplateID)
	config := func(templateSource string) string {
		stepsMode := fmt.Sprintf("steps = %q", explicitSteps)
		if templateSource != "" {
			stepsMode = fmt.Sprintf("pipeline_template_id = data.buildkite_pipeline_template.%s.id", templateSource)
		}
		return fixtureConfig + fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = %q
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				default_team_id = data.buildkite_team.nonadmin.id
				%s
			}
		`, pipelineName, stepsMode)
	}
	fixtureChecks := []resource.TestCheckFunc{}
	for _, source := range []string{"by_name", "by_id"} {
		dataAddress := "data.buildkite_pipeline_template." + source
		fixtureChecks = append(fixtureChecks,
			resource.TestCheckResourceAttr(dataAddress, "id", testAccFixtureTemplateID),
			resource.TestCheckResourceAttr(dataAddress, "uuid", testAccFixtureTemplateUUID),
			resource.TestCheckResourceAttr(dataAddress, "name", testAccFixtureTemplateName),
			resource.TestCheckResourceAttr(dataAddress, "available", "true"),
			resource.TestCheckResourceAttr(dataAddress, "configuration", "steps: []"),
		)
	}
	checkFixtures := resource.ComposeAggregateTestCheckFunc(fixtureChecks...)
	var pipelineID, pipelineUUID, pipelineSlug string
	check := func(withTemplate bool) resource.TestCheckFunc {
		modeChecks := resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(address, "pipeline_template_id", testAccFixtureTemplateID),
			resource.TestCheckNoResourceAttr(address, "steps"),
		)
		if !withTemplate {
			modeChecks = resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckNoResourceAttr(address, "pipeline_template_id"),
				resource.TestCheckResourceAttr(address, "steps", explicitSteps),
			)
		}
		return resource.ComposeAggregateTestCheckFunc(
			checkFixtures,
			modeChecks,
			resource.TestCheckResourceAttr(address, "name", pipelineName),
			resource.TestCheckResourceAttr(address, "visibility", "PRIVATE"),
			resource.TestCheckResourceAttrPair(address, "default_team_id", "data.buildkite_team.nonadmin", "id"),
			func(s *terraform.State) error {
				p := s.RootModule().Resources[address].Primary
				if pipelineID == "" {
					pipelineID, pipelineUUID, pipelineSlug = p.ID, p.Attributes["uuid"], p.Attributes["slug"]
				}
				if pipelineID == "" || pipelineUUID == "" || pipelineSlug == "" || p.ID != pipelineID || p.Attributes["uuid"] != pipelineUUID || p.Attributes["slug"] != pipelineSlug {
					return fmt.Errorf("pipeline identity is missing or changed")
				}
				remote, err := getPipeline(context.Background(), genqlientGraphql,
					fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineSlug))
				if err != nil {
					return err
				}
				if remote.Pipeline.Id != pipelineID || remote.Pipeline.PipelineUuid != pipelineUUID || remote.Pipeline.Name != pipelineName || remote.Pipeline.Visibility != PipelineVisibilityPrivate {
					return fmt.Errorf("remote pipeline identity or private visibility does not match")
				}
				templateID, steps := "", explicitSteps
				if withTemplate {
					templateID, steps = testAccFixtureTemplateID, "steps: []"
				}
				remoteTemplateID := remote.Pipeline.PipelineTemplate.Id
				if (remoteTemplateID == nil && templateID != "") || (remoteTemplateID != nil && *remoteTemplateID != templateID) || remote.Pipeline.Steps.Yaml != steps {
					return fmt.Errorf("remote pipeline template assignment or steps do not match the expected mode")
				}
				teamID := s.RootModule().Resources["data.buildkite_team.nonadmin"].Primary.ID
				for _, edge := range remote.Pipeline.Teams.Edges {
					if edge.Node.Team.Id == teamID && edge.Node.AccessLevel == PipelineAccessLevelsManageBuildAndRead {
						return nil
					}
				}
				return fmt.Errorf("remote pipeline lost its initial team's Full Access")
			},
		)
	}
	inPlaceUpdate := resource.ConfigPlanChecks{
		PreApply: []plancheck.PlanCheck{
			plancheck.ExpectResourceAction(address, plancheck.ResourceActionUpdate),
		},
		PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccNonAdminPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy:             testAccCheckPipelineDestroy,
		Steps: []resource.TestStep{
			{Config: config("by_name"), Check: check(true)},
			{RefreshState: true, Check: check(true)},
			{
				ResourceName:            address,
				ImportState:             true,
				ImportStateIdFunc:       testAccImportIDFromAttributes(address, "slug"),
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"default_team_id", "provider_settings"},
			},
			{Config: config(""), Check: check(false), ConfigPlanChecks: inPlaceUpdate},
			{RefreshState: true, Check: check(false)},
			{Config: config("by_id"), Check: check(true), ConfigPlanChecks: inPlaceUpdate},
			{
				Config: fixtureConfig,
				Check: resource.ComposeAggregateTestCheckFunc(
					checkFixtures,
					func(s *terraform.State) error {
						if _, exists := s.RootModule().Resources[address]; exists {
							return fmt.Errorf("deleted pipeline remains in Terraform state")
						}
						remote, err := getNode(context.Background(), genqlientGraphql, pipelineID)
						if err != nil {
							return err
						}
						if remote.Node != nil {
							return fmt.Errorf("deleted pipeline remains in the API")
						}
						return nil
					},
				),
			},
		},
	})
}

func TestAccNonAdminPipelineRESTSettings(t *testing.T) {
	pipelineName := testAccResourceName() + "-nonadmin-rest"
	slug := testAccResourceName() + "-custom"
	renamedSlug := slug + "-renamed"
	teamSlug := os.Getenv("BUILDKITE_NONADMIN_TEAM_SLUG")
	if teamSlug == "" {
		teamSlug = "everyone"
	}
	config := func(slug string, publishCommitStatus bool) string {
		return fmt.Sprintf(`
			data "buildkite_team" "nonadmin" {
				slug = %q
			}

			resource "buildkite_pipeline" "pipeline" {
				name = %q
				slug = %q
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				default_team_id = data.buildkite_team.nonadmin.id
				provider_settings = {
					trigger_mode = "none"
					publish_commit_status = %t
				}
			}
		`, teamSlug, pipelineName, slug, publishCommitStatus)
	}
	var pipelineID string
	check := func(slug string, publishCommitStatus bool) resource.TestCheckFunc {
		return resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", slug),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PRIVATE"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.trigger_mode", "none"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_commit_status", fmt.Sprint(publishCommitStatus)),
			resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "default_team_id", "data.buildkite_team.nonadmin", "id"),
			func(s *terraform.State) error {
				pipeline := s.RootModule().Resources["buildkite_pipeline.pipeline"]
				if pipelineID == "" {
					pipelineID = pipeline.Primary.ID
				} else if pipeline.Primary.ID != pipelineID {
					return fmt.Errorf("pipeline was recreated: %s became %s", pipelineID, pipeline.Primary.ID)
				}
				remote, err := getPipeline(context.Background(), genqlientGraphql,
					fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), slug))
				if err != nil {
					return err
				}
				if remote.Pipeline.Id != pipelineID || remote.Pipeline.Name != pipelineName || remote.Pipeline.Slug != slug {
					return fmt.Errorf("remote pipeline does not match the expected ID, name, and custom slug")
				}
				teamID := s.RootModule().Resources["data.buildkite_team.nonadmin"].Primary.ID
				for _, edge := range remote.Pipeline.Teams.Edges {
					if edge.Node.Team.Id == teamID && edge.Node.AccessLevel == PipelineAccessLevelsManageBuildAndRead {
						return nil
					}
				}
				return fmt.Errorf("remote pipeline lost its initial team with MANAGE_BUILD_AND_READ access")
			},
		)
	}

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccNonAdminPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy:             testAccCheckPipelineDestroy,
		Steps: []resource.TestStep{
			{
				Config: config(slug, false),
				Check:  check(slug, false),
			},
			{
				Config: config(renamedSlug, true),
				Check:  check(renamedSlug, true),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				RefreshState: true,
				Check:        check(renamedSlug, true),
			},
			{
				ResourceName:            "buildkite_pipeline.pipeline",
				ImportState:             true,
				ImportStateIdFunc:       testAccImportIDFromAttributes("buildkite_pipeline.pipeline", "slug"),
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"default_team_id"},
			},
		},
	})
}

func TestAccBuildkitePipelineResource(t *testing.T) {
	t.Parallel()
	compareRemoteValue := func(prop func() any, value any) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			if v := prop(); v != value {
				return fmt.Errorf("expected (%v) does not match actual (%v)", value, v)
			}
			return nil
		}
	}
	aggregateRemoteCheck := func(pipeline *getPipelinePipeline) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			var err error
			p := s.RootModule().Resources["buildkite_pipeline.pipeline"]

			err = errors.Join(compareRemoteValue(func() any { return pipeline.Name }, p.Primary.Attributes["name"])(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.Steps.Yaml }, defaultSteps)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.Repository.Url }, "https://github.com/buildkite/terraform-provider-buildkite.git")(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.AllowRebuilds }, true)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return *pipeline.DefaultTimeoutInMinutes }, 0)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return *pipeline.MaximumTimeoutInMinutes }, 0)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.BranchConfiguration }, (*string)(nil))(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.Cluster.Id }, (*string)(nil))(s), err)
			err = errors.Join(compareRemoteValue(func() any { return string(pipeline.Visibility) }, "PRIVATE")(s), err)

			return err
		}
	}

	aggregateRemoteCheckWithTemplateSteps := func(pipeline *getPipelinePipeline) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			var err error
			p := s.RootModule().Resources["buildkite_pipeline.pipeline"]

			err = errors.Join(compareRemoteValue(func() any { return pipeline.Name }, p.Primary.Attributes["name"])(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.Repository.Url }, "https://github.com/buildkite/terraform-provider-buildkite.git")(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.AllowRebuilds }, true)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return *pipeline.DefaultTimeoutInMinutes }, 0)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return *pipeline.MaximumTimeoutInMinutes }, 0)(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.BranchConfiguration }, (*string)(nil))(s), err)
			err = errors.Join(compareRemoteValue(func() any { return pipeline.Cluster.Id }, (*string)(nil))(s), err)

			return err
		}
	}

	t.Run("create pipeline with only required attributes", func(t *testing.T) {
		var pipeline getPipelinePipeline
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						// check computed values get set
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "badge_url"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "id"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "uuid"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "webhook_url"),
						// check api values are expected
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							pipeline = resp.Pipeline
							return err
						},
						aggregateRemoteCheck(&pipeline),
						// check state values are correct
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "branch_configuration"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "cluster_id"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "cluster_name"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "allow_rebuilds", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds_branch_filter", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "default_branch", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "default_timeout_in_minutes", "0"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "description", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "maximum_timeout_in_minutes", "0"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds_branch_filter", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", fmt.Sprint(strings.ToLower(pipelineName))),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
						// check lists are empty
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "tags.#", "0"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "tags.#"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.#", "0"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "provider_settings.#"),
					),
				},
				{
					ResourceName:  "buildkite_pipeline.pipeline",
					ImportState:   true,
					ImportStateId: pipeline.Id,
				},
				{
					// the pipeline slug is also accepted
					ResourceName:            "buildkite_pipeline.pipeline",
					ImportState:             true,
					ImportStateIdFunc:       testAccImportIDFromAttributes("buildkite_pipeline.pipeline", "slug"),
					ImportStateVerify:       true,
					ImportStateVerifyIgnore: []string{"provider_settings"},
				},
			},
		})
	})

	t.Run("update pipeline with only required attributes", func(t *testing.T) {
		var pipeline getPipelinePipeline
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check api values are expected
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							pipeline = resp.Pipeline
							return err
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider.git"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check the pipeline IDs are the same (so it wasn't recreated)
						func(s *terraform.State) error {
							p := s.RootModule().Resources["buildkite_pipeline.pipeline"]
							if p.Primary.ID != pipeline.Id {
								return fmt.Errorf("Pipelines do not match: %s %s", pipeline.Id, p.Primary.ID)
							}
							return nil
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
			},
		})
	})

	t.Run("set user defined slug for existing pipeline", func(t *testing.T) {
		var pipeline getPipelinePipeline
		pipelineName := testAccResourceName()
		slugName := strings.ToLower(testAccResourceName())

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check api values are expected
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							pipeline = resp.Pipeline
							return err
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							slug = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName, slugName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check the pipeline IDs are the same (so it wasn't recreated)
						func(s *terraform.State) error {
							p := s.RootModule().Resources["buildkite_pipeline.pipeline"]
							if p.Primary.ID != pipeline.Id {
								return fmt.Errorf("Pipelines do not match: %s %s", pipeline.Id, p.Primary.ID)
							}
							return nil
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", slugName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
				{
					// A rename keeps the configured slug, and the new name reaches the API with it
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s-renamed"
							slug = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName, slugName),
					Check: resource.ComposeAggregateTestCheckFunc(
						func(s *terraform.State) error {
							resp, err := getPipeline(context.Background(), genqlientGraphql, fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), slugName))
							if err != nil {
								return err
							}
							if resp.Pipeline.Id != pipeline.Id {
								return fmt.Errorf("Pipelines do not match: %s %s", pipeline.Id, resp.Pipeline.Id)
							}
							if want := pipelineName + "-renamed"; resp.Pipeline.Name != want {
								return fmt.Errorf("API name = %q, want %q", resp.Pipeline.Name, want)
							}
							return nil
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName+"-renamed"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", slugName),
					),
				},
			},
		})
	})

	t.Run("remove user defined slug from existing pipeline", func(t *testing.T) {
		var pipeline getPipelinePipeline
		pipelineId := testAccResourceName()
		pipelineName := fmt.Sprintf("%s - TesT --- PipeLine", pipelineId)
		slugName := strings.ToLower(testAccResourceName())

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							slug = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName, slugName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check api values are expected
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), slugName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							pipeline = resp.Pipeline
							return err
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", slugName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
				{
					// The API only generates a slug when the name changes, so removing the custom slug
					// keeps it, and the plan has to say so rather than promise a new one
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", slugName),
					),
				},
				{
					// A rename without a custom slug generates the slug from the new name
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s Renamed"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check the pipeline IDs are the same (so it wasn't recreated)
						func(s *terraform.State) error {
							p := s.RootModule().Resources["buildkite_pipeline.pipeline"]
							if p.Primary.ID != pipeline.Id {
								return fmt.Errorf("Pipelines do not match: %s %s", pipeline.Id, p.Primary.ID)
							}
							return nil
						},
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName+" Renamed"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", fmt.Sprintf("%s-test-pipeline-renamed", strings.ToLower(pipelineId))),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
			},
		})
	})

	t.Run("create pipeline with a pipeline template", func(t *testing.T) {
		var pipeline getPipelinePipeline
		pipelineName := testAccResourceName()
		templateName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline_template" "template_foo" {
				name = "%s-template"
				configuration = "steps:\n  - label: \":pipeline:\"\n    command: \"buildkite-agent pipeline upload .buildkite/dev.yaml\""
				available = true
			}

			resource "buildkite_pipeline" "pipeline" {
				depends_on = [buildkite_pipeline_template.template_foo]
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				pipeline_template_id = buildkite_pipeline_template.template_foo.id
			}
		`, templateName, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						// check computed values get set
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "badge_url"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "id"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "steps"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "uuid"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "webhook_url"),
						resource.TestCheckResourceAttrSet("buildkite_pipeline.pipeline", "pipeline_template_id"),

						// check api values are expected
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							pipeline = resp.Pipeline
							return err
						},
						aggregateRemoteCheckWithTemplateSteps(&pipeline),
						// check state values are correct
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "branch_configuration"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "cluster_id"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "cluster_name"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "allow_rebuilds", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds_branch_filter", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "default_branch", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "default_timeout_in_minutes", "0"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "description", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "maximum_timeout_in_minutes", "0"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds_branch_filter", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "slug", fmt.Sprint(strings.ToLower(pipelineName))),

						// check lists are empty
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "tags.#", "0"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "tags.#"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.#", "0"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "provider_settings.#"),
					),
				},
			},
		})
	})

	t.Run("create pipeline with empty attributes", func(t *testing.T) {
		var pipeline *getPipelinePipeline
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				tags = []
				provider_settings = {}
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						// check api values are expected
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							pipeline = &resp.Pipeline
							return err
						},
						// tags on the remote should be empty
						func(s *terraform.State) error {
							if len(pipeline.Tags) != 0 {
								return fmt.Errorf("Remote tags are not empty")
							}
							return nil
						},
						// check lists are empty
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "tags.#", "0"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "tags.#"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.trigger_mode", ""),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issues", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_requests", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_edited", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_pull_request_builds_for_existing_commits", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_branches", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_commit_status", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.use_step_key_as_commit_status", "false"),
					),
				},
			},
		})
	})

	t.Run("empty emoji is kept when the API reads it back as null", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := func(emoji string) string {
			return fmt.Sprintf(`
				resource "buildkite_pipeline" "pipeline" {
					name = "%s"
					repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
					emoji = "%s"
				}
			`, pipelineName, emoji)
		}

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config(""),
					Check:  resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "emoji", ""),
				},
				{
					Config: config(":buildkite:"),
					Check:  resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "emoji", ":buildkite:"),
				},
				{
					Config: config(""),
					Check:  resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "emoji", ""),
				},
			},
		})
	})

	t.Run("manages github webhooks", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()
		config := func(enabled bool) string {
			return fmt.Sprintf(`
				resource "buildkite_cluster" "cluster" {
					name = "%s"
				}
				resource "buildkite_pipeline" "pipeline" {
					name = "%s"
					repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
					cluster_id = buildkite_cluster.cluster.id
					github_webhooks_enabled = %t
				}
			`, clusterName, pipelineName, enabled)
		}
		// Confirm the webhooks are enabled or disabled in Buildkite's system
		checkRemote := func(enabled bool) resource.TestCheckFunc {
			return func(s *terraform.State) error {
				var webhooks struct {
					Enabled bool `json:"enabled"`
				}
				path := fmt.Sprintf("/v2/organizations/%s/pipelines/%s/github-webhooks", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
				if err := getTestClient().makeRequest(context.Background(), "GET", path, nil, &webhooks); err != nil {
					return err
				}
				if webhooks.Enabled != enabled {
					return fmt.Errorf("Remote github webhooks enabled does not match. Expected: %t, got: %t", enabled, webhooks.Enabled)
				}
				return nil
			}
		}

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config(false),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "github_webhooks_enabled", "false"),
						checkRemote(false),
					),
				},
				{
					Config: config(true),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{
							plancheck.ExpectEmptyPlan(),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "github_webhooks_enabled", "true"),
						checkRemote(true),
					),
				},
				{
					// the setting is only read when it is managed, so it is not part of the imported state
					// (provider_settings is the opposite: import always reads it)
					ResourceName:            "buildkite_pipeline.pipeline",
					ImportState:             true,
					ImportStateVerify:       true,
					ImportStateVerifyIgnore: []string{"github_webhooks_enabled", "provider_settings"},
				},
			},
		})
	})

	t.Run("create pipeline setting all attributes", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_cluster" "cluster" {
				name = "%s"
			}
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				cluster_id = buildkite_cluster.cluster.id
				allow_rebuilds = false
				cancel_intermediate_builds = true
				cancel_intermediate_builds_branch_filter = "!main"
				color = "#ebd8f0"
				branch_configuration = "main"
				default_branch = "main"
				default_timeout_in_minutes = 20
				emoji = ":buildkite:"
				maximum_timeout_in_minutes = 30
				description = "terraform test"
				skip_intermediate_builds = true
				skip_intermediate_builds_branch_filter = "!main"
				tags = ["llama"]
				provider_settings = {
					trigger_mode = "code"
					build_issues = true
					build_pull_requests = true
					skip_builds_for_existing_commits = true
					build_branches = true
					build_tags = true
					build_pull_request_ready_for_review = true
					build_pull_request_merge_commits = true
					cancel_deleted_branch_builds = true
					filter_enabled = true
					filter_condition = "true"
					publish_commit_status = true
					publish_blocked_as_pending = true
					publish_commit_status_per_step = true
					use_step_key_as_commit_status = true
					separate_pull_request_statuses = true
					build_merge_group_checks_requested = true
					cancel_when_merge_group_destroyed = true
					use_merge_group_base_commit_for_git_diff_base = true
					build_issue_comment_created = true
					issue_comment_command_word = "ci-force-rerun"
					issue_comment_match_mode = "exact"
					build_pull_request_review_comment_created = true
					review_comment_command_word = "ci-review-rerun"
					review_comment_match_mode = "contains"
					build_pull_request_dequeued = true
					build_pull_request_reopened = true
					build_pull_request_stacks = true
					github_workflow_access_tokens_enabled = true
					skip_builds_for_closed_pull_requests = true
					prevent_custom_statuses_from_using_buildkite_prefix = true
					build_check_run_completed = true
					build_create_event = true
					build_deployment_status_created = true
					build_pull_request_converted_to_draft = true
					build_pull_request_edited = true
					build_pull_request_review_requested = true
					build_pull_request_review_dismissed = true
					build_pull_request_review_submitted = true
					build_release_created = true
					build_release_published = true
					build_release_released = true
				}
			}
		`, clusterName, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_id", "buildkite_cluster.cluster", "id"),
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_name", "buildkite_cluster.cluster", "name"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "tags.0", "llama"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "allow_rebuilds", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds_branch_filter", "!main"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "branch_configuration", "main"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "color", "#ebd8f0"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "default_branch", "main"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "default_timeout_in_minutes", "20"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "maximum_timeout_in_minutes", "30"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "description", "terraform test"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "emoji", ":buildkite:"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds_branch_filter", "!main"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.trigger_mode", "code"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issues", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_requests", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_builds_for_existing_commits", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_branches", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_tags", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_ready_for_review", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_merge_commits", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.cancel_deleted_branch_builds", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.filter_enabled", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.filter_condition", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_commit_status", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_blocked_as_pending", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_commit_status_per_step", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.use_step_key_as_commit_status", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.separate_pull_request_statuses", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_merge_group_checks_requested", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.cancel_when_merge_group_destroyed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.use_merge_group_base_commit_for_git_diff_base", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issue_comment_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_command_word", "ci-force-rerun"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_match_mode", "exact"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_comment_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_command_word", "ci-review-rerun"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_match_mode", "contains"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_dequeued", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_reopened", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_stacks", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.github_workflow_access_tokens_enabled", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_builds_for_closed_pull_requests", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.prevent_custom_statuses_from_using_buildkite_prefix", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_check_run_completed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_create_event", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_deployment_status_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_converted_to_draft", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_edited", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_requested", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_dismissed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_submitted", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_release_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_release_published", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_release_released", "true"),
					),
				},
				{
					// Refresh-only: re-reads state via Read, which now sources provider_settings
					// from GraphQL. Unchanged values prove the GraphQL-sourced read is
					// value-equivalent to what was written via REST, including the
					// issue_comment_match_mode enum (lowercased to match the schema) and
					// use_step_key_as_commit_status.
					RefreshState:       true,
					ExpectNonEmptyPlan: false,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.trigger_mode", "code"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issues", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_merge_commits", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issue_comment_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_command_word", "ci-force-rerun"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_match_mode", "exact"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_comment_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_command_word", "ci-review-rerun"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_match_mode", "contains"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_dequeued", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_reopened", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.use_step_key_as_commit_status", "true"),
					),
				},
				{
					// SUP-2592: importing a pipeline must populate provider_settings from the
					// API, not just leave it as whatever was (or wasn't) in prior state.
					// ImportStateVerify diffs every flatmapped attribute - including
					// provider_settings.* - between pre-import and post-import state.
					ResourceName:      "buildkite_pipeline.pipeline",
					ImportState:       true,
					ImportStateVerify: true,
				},
			},
		})
	})

	t.Run("provider_settings left out of the configuration keep the API defaults", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()
		config := func(extra string) string {
			return fmt.Sprintf(`
				resource "buildkite_cluster" "cluster" {
					name = "%s"
				}
				resource "buildkite_pipeline" "pipeline" {
					name = "%s"
					repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
					cluster_id = buildkite_cluster.cluster.id
					provider_settings = {
						trigger_mode = "none"
						build_branches = false
						build_tags = false
						build_pull_requests = true
						%s
					}
				}
			`, clusterName, pipelineName, extra)
		}

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroy,
			Steps: []resource.TestStep{
				{
					// both default to true in Buildkite and must not be sent as false just because they are unset
					Config: config(""),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_builds_for_closed_pull_requests", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.prevent_custom_statuses_from_using_buildkite_prefix", "true"),
					),
				},
				{
					Config: config("skip_builds_for_closed_pull_requests = false\nprevent_custom_statuses_from_using_buildkite_prefix = false"),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_builds_for_closed_pull_requests", "false"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.prevent_custom_statuses_from_using_buildkite_prefix", "false"),
					),
				},
			},
		})
	})

	t.Run("provider_settings without comment match modes settles after apply", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroy,
			Steps: []resource.TestStep{
				{
					// the REST API returns "" for an unset match mode while a refresh reads null, so the
					// output below turned into a change on every plan that followed an apply
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cluster_id = buildkite_cluster.cluster.id
							provider_settings = {
								trigger_mode = "code"
								build_pull_requests = true
							}
						}
						output "provider_settings" {
							value = buildkite_pipeline.pipeline.provider_settings
						}
					`, clusterName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_match_mode"),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_match_mode"),
					),
				},
			},
		})
	})

	t.Run("update pipeline setting all attributes", func(t *testing.T) {
		var pipeline getPipelinePipeline
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
					// check api values are expected
					Check: func(s *terraform.State) error {
						slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
						resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
						pipeline = resp.Pipeline
						return err
					},
				},
				{
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cluster_id = buildkite_cluster.cluster.id
							allow_rebuilds = false
							cancel_intermediate_builds = true
							cancel_intermediate_builds_branch_filter = "!main"
							branch_configuration = "main"
							default_branch = "main"
							default_timeout_in_minutes = 20
							maximum_timeout_in_minutes = 30
							description = "terraform test"
							skip_intermediate_builds = true
							skip_intermediate_builds_branch_filter = "!main"
							tags = ["llama"]
							provider_settings = {
								trigger_mode = "code"
								build_pull_requests = true
								skip_builds_for_existing_commits = true
								build_branches = true
								build_tags = true
								build_pull_request_ready_for_review = true
								build_pull_request_merge_commits = true
								build_pull_request_labels_changed = true
								build_pull_request_base_branch_changed = true
								cancel_deleted_branch_builds = true
								filter_enabled = true
								filter_condition = "true"
								publish_commit_status = true
								publish_blocked_as_pending = true
								publish_commit_status_per_step = true
								use_step_key_as_commit_status = true
								separate_pull_request_statuses = true
								ignore_default_branch_pull_requests = true
								build_merge_group_checks_requested = true
								cancel_when_merge_group_destroyed = true
								use_merge_group_base_commit_for_git_diff_base = true
								build_issue_comment_created = true
								issue_comment_command_word = "/deploy"
								issue_comment_match_mode = "contains"
								build_pull_request_review_comment_created = true
								review_comment_command_word = "/review"
								review_comment_match_mode = "exact"
								build_pull_request_dequeued = true
								build_pull_request_reopened = true
								build_pull_request_stacks = true
								github_workflow_access_tokens_enabled = true
								skip_builds_for_closed_pull_requests = true
								prevent_custom_statuses_from_using_buildkite_prefix = true
								build_check_run_completed = true
								build_create_event = true
								build_deployment_status_created = true
								build_pull_request_converted_to_draft = true
								build_pull_request_edited = true
								build_pull_request_review_requested = true
								build_pull_request_review_dismissed = true
								build_pull_request_review_submitted = true
								build_release_created = true
								build_release_published = true
								build_release_released = true
							}
						}
					`, clusterName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						// check the pipeline IDs are the same (so it wasn't recreated)
						func(s *terraform.State) error {
							p := s.RootModule().Resources["buildkite_pipeline.pipeline"]
							if p.Primary.ID != pipeline.Id {
								return fmt.Errorf("Pipelines do not match: %s %s", pipeline.Id, p.Primary.ID)
							}
							return nil
						},
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_id", "buildkite_cluster.cluster", "id"),
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_name", "buildkite_cluster.cluster", "name"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.ignore_default_branch_pull_requests", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_merge_commits", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_labels_changed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_base_branch_changed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.use_step_key_as_commit_status", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_merge_group_checks_requested", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.cancel_when_merge_group_destroyed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.use_merge_group_base_commit_for_git_diff_base", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issue_comment_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_command_word", "/deploy"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.issue_comment_match_mode", "contains"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_comment_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_command_word", "/review"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.review_comment_match_mode", "exact"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_dequeued", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_reopened", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_stacks", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.github_workflow_access_tokens_enabled", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_builds_for_closed_pull_requests", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.prevent_custom_statuses_from_using_buildkite_prefix", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_check_run_completed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_create_event", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_deployment_status_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_converted_to_draft", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_edited", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_requested", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_dismissed", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_review_submitted", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_release_created", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_release_published", "true"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_release_released", "true"),
						aggregateRemoteCheck(&pipeline),
					),
				},
			},
		})
	})

	t.Run("changing cluster_id updates cluster_name without inconsistency error", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterNameA := testAccResourceName()
		clusterNameB := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster_a" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cluster_id = buildkite_cluster.cluster_a.id
						}
					`, clusterNameA, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_id", "buildkite_cluster.cluster_a", "id"),
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_name", "buildkite_cluster.cluster_a", "name"),
					),
				},
				{
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster_a" {
							name = "%s"
						}
						resource "buildkite_cluster" "cluster_b" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cluster_id = buildkite_cluster.cluster_b.id
						}
					`, clusterNameA, clusterNameB, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_id", "buildkite_cluster.cluster_b", "id"),
						resource.TestCheckResourceAttrPair("buildkite_pipeline.pipeline", "cluster_name", "buildkite_cluster.cluster_b", "name"),
					),
				},
			},
		})
	})

	t.Run("pipeline is recreated if removed", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: func(s *terraform.State) error {
						// remove the pipeline
						pipeline := s.RootModule().Resources["buildkite_pipeline.pipeline"]
						_, err := deletePipeline(context.Background(), genqlientGraphql, pipeline.Primary.ID)
						return err
					},
					ExpectNonEmptyPlan: true,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{
							// expect terraform to plan a new create
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionCreate),
						},
					},
				},
			},
		})
	})

	t.Run("pipeline can be deleted", func(t *testing.T) {
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
				},
			},
		})
	})

	t.Run("pipeline with cluster can be deleted", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cluster_id = buildkite_cluster.cluster.id
						}
					`, clusterName, pipelineName),
				},
			},
		})
	})

	t.Run("empty provider_settings updated from v0 to v1", func(t *testing.T) {
		pipelineName := testAccResourceName()

		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
			}
		`, pipelineName)

		// change repo name to trigger a resource update as well
		configNested := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-Provider-buildkite.git"
			}
		`, pipelineName)

		check := resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
			// Ensure that v0 pipeline's provider_settings is a list of length 1 in state & defaulted attributes are at index 0
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.#", "0"),
		)

		checkNested := resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-Provider-buildkite.git"),
			// Ensure that v1 pipeline's provider_settings defaulted attributes are nested in state when upgraded from v0
			resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "provider_settings"),
		)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck: func() { testAccPreCheck(t) },
			Steps: []resource.TestStep{
				{
					Config: config,
					ExternalProviders: map[string]resource.ExternalProvider{
						"buildkite": {
							Source:            "registry.terraform.io/buildkite/buildkite",
							VersionConstraint: "0.27.0",
						},
					},
					Check: check,
				},
				{
					Config:                   configNested,
					ProtoV6ProviderFactories: protoV6ProviderFactories(),
					Check:                    checkNested,
				},
			},
		})
	})

	t.Run("filled provider_settings updated from v0 to v1", func(t *testing.T) {
		pipelineName := testAccResourceName()

		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				provider_settings {
					trigger_mode = "code"
					build_pull_requests = true
					skip_builds_for_existing_commits = true
					build_branches = true
					build_tags = true
					build_pull_request_ready_for_review = true
					cancel_deleted_branch_builds = true
					filter_enabled = true
					filter_condition = "true"
					publish_commit_status = true
					publish_blocked_as_pending = true
					publish_commit_status_per_step = true
					separate_pull_request_statuses = true
				}
			}
		`, pipelineName)

		configNested := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				provider_settings = {
					trigger_mode = "code"
					build_pull_requests = true
					skip_builds_for_existing_commits = true
					build_branches = true
					build_tags = true
					build_pull_request_ready_for_review = true
					cancel_deleted_branch_builds = true
					filter_enabled = true
					filter_condition = "true"
					publish_commit_status = true
					publish_blocked_as_pending = true
					publish_commit_status_per_step = true
					separate_pull_request_statuses = true
				}
			}
		`, pipelineName)

		check := resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
			// Ensure that v0 pipeline's provider_settings is a list of length 1 in state, attributes set and are at index 0
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.#", "1"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.build_branches", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.build_pull_requests", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.build_pull_request_ready_for_review", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.build_tags", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.cancel_deleted_branch_builds", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.filter_condition", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.filter_enabled", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.publish_blocked_as_pending", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.publish_commit_status", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.publish_commit_status_per_step", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.separate_pull_request_statuses", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.skip_builds_for_existing_commits", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.skip_pull_request_builds_for_existing_commits", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.0.trigger_mode", "code"),
		)

		checkNested := resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
			// Ensure that v1 pipeline's provider_settings set attributes are nested in state when upgraded from v0
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_branches", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_issues", "false"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_requests", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_pull_request_ready_for_review", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.build_tags", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.cancel_deleted_branch_builds", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.filter_condition", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.filter_enabled", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_blocked_as_pending", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_commit_status", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.publish_commit_status_per_step", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.separate_pull_request_statuses", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_builds_for_existing_commits", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.skip_pull_request_builds_for_existing_commits", "true"),
			resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.trigger_mode", "code"),
		)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck: func() { testAccPreCheck(t) },
			Steps: []resource.TestStep{
				{
					Config: config,
					ExternalProviders: map[string]resource.ExternalProvider{
						"buildkite": {
							Source:            "registry.terraform.io/buildkite/buildkite",
							VersionConstraint: "0.27.0",
						},
					},
					Check: check,
				},
				{
					Config:                   configNested,
					ProtoV6ProviderFactories: protoV6ProviderFactories(),
					Check:                    checkNested,
				},
			},
		})
	})

	t.Run("provider_settings attributes can be removed without state change", func(t *testing.T) {
		pipelineName := testAccResourceName()
		clusterName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							provider_settings = {
								trigger_mode = "none"
							}
						}
					`, clusterName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "repository", "https://github.com/buildkite/terraform-provider-buildkite.git"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.trigger_mode", "none"),
					),
				},
				{
					Config: fmt.Sprintf(`
						resource "buildkite_cluster" "cluster" {
							name = "%s"
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cluster_id = buildkite_cluster.cluster.id
							provider_settings = {}
						}
					`, clusterName, pipelineName),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{
							plancheck.ExpectEmptyPlan(),
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionNoop),
						},
					},
				},
			},
		})
	})

	t.Run("provider_settings produces empty plan on re-apply", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				provider_settings = {}
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
				},
				{
					Config: config,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{
							plancheck.ExpectEmptyPlan(),
						},
					},
				},
			},
		})
	})

	t.Run("create in template mode and change template configuration afterwards", func(t *testing.T) {
		templateName := testAccResourceName()
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: []"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							pipeline_template_id = buildkite_pipeline_template.template.id
						}
					`, templateName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "steps"),
					),
				},
				{
					// now change the template steps, we dont expect the pipeline to change at all
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: [command: echo hello]"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							pipeline_template_id = buildkite_pipeline_template.template.id
						}
					`, templateName, pipelineName),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction("buildkite_pipeline_template.template", plancheck.ResourceActionUpdate),
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionNoop),
						},
					},
				},
			},
		})
	})

	t.Run("create in template mode and change to explicit steps mode", func(t *testing.T) {
		templateName := testAccResourceName()
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: []"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							pipeline_template_id = buildkite_pipeline_template.template.id
						}
					`, templateName, pipelineName),
					Check: resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
				},
				{
					// now remove the template and set steps
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: []"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							steps = "steps: []"
						}
					`, templateName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", "steps: []"),
					),
				},
			},
		})
	})

	t.Run("create in template mode and change to implicit steps mode", func(t *testing.T) {
		templateName := testAccResourceName()
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: []"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							pipeline_template_id = buildkite_pipeline_template.template.id
						}
					`, templateName, pipelineName),
					Check: resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
				},
				{
					// now remove the template and steps which should use the default
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: []"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, templateName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
			},
		})
	})

	t.Run("create in implicit steps mode and change to template mode", func(t *testing.T) {
		templateName := testAccResourceName()
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", defaultSteps),
					),
				},
				// now convert to using a template and confirm steps are empty
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: []"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							pipeline_template_id = buildkite_pipeline_template.template.id
						}
					`, templateName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "steps"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
					),
				},
			},
		})
	})

	t.Run("create in explicit steps mode and change to template mode", func(t *testing.T) {
		templateName := testAccResourceName()
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							steps = "steps: []"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "steps", "steps: []"),
					),
				},
				// now convert to using a template and confirm steps are empty
				{
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline_template" "template" {
							name = "%s"
							configuration = "steps: [command: echo hello]"
							available = true
						}
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							pipeline_template_id = buildkite_pipeline_template.template.id
						}
					`, templateName, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckNoResourceAttr("buildkite_pipeline.pipeline", "steps"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "name", pipelineName),
					),
				},
			},
		})
	})

	t.Run("reject conditional expressions in branch filter fields", func(t *testing.T) {
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					// Test rejection of conditional syntax in cancel_intermediate_builds_branch_filter
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cancel_intermediate_builds = true
							cancel_intermediate_builds_branch_filter = "build.branch !~ foo"
						}
					`, pipelineName),
					ExpectError: regexp.MustCompile(`Invalid branch filter pattern`),
				},
				{
					// Test rejection of conditional syntax in skip_intermediate_builds_branch_filter
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							skip_intermediate_builds = true
							skip_intermediate_builds_branch_filter = "build.branch =~ /bar/"
						}
					`, pipelineName),
					ExpectError: regexp.MustCompile(`Invalid branch filter pattern`),
				},
				{
					// Test rejection of conditional syntax in branch_configuration
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							branch_configuration = "build.branch == 'main'"
						}
					`, pipelineName),
					ExpectError: regexp.MustCompile(`Invalid branch filter pattern`),
				},
				{
					// Test valid simple glob patterns (no conditional operators)
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cancel_intermediate_builds = true
							cancel_intermediate_builds_branch_filter = "!main"
							skip_intermediate_builds = true
							skip_intermediate_builds_branch_filter = "feature/*"
							branch_configuration = "main"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds_branch_filter", "!main"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds_branch_filter", "feature/*"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "branch_configuration", "main"),
					),
				},
				{
					// Test multiple glob patterns in a single field
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							cancel_intermediate_builds = true
							cancel_intermediate_builds_branch_filter = "!main !develop"
							skip_intermediate_builds = true
							skip_intermediate_builds_branch_filter = "feature/* bugfix/*"
							branch_configuration = "*-staging *-production"
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "cancel_intermediate_builds_branch_filter", "!main !develop"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "skip_intermediate_builds_branch_filter", "feature/* bugfix/*"),
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "branch_configuration", "*-staging *-production"),
					),
				},
			},
		})
	})

	t.Run("validate regex patterns in filter_condition", func(t *testing.T) {
		pipelineName := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					// Test invalid regex pattern without forward slashes in filter_condition
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							provider_settings = {
								trigger_mode = "code"
								filter_enabled = true
								filter_condition = "build.branch =~ feature"
							}
						}
					`, pipelineName),
					ExpectError: regexp.MustCompile(`Invalid regex pattern syntax`),
				},
				{
					// Test valid regex pattern with forward slashes in filter_condition
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							provider_settings = {
								trigger_mode = "code"
								filter_enabled = true
								filter_condition = "build.branch =~ /^feature\\/.*/"
							}
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.filter_condition", "build.branch =~ /^feature\\/.*/"),
					),
				},
				{
					// Test valid conditional without regex operators
					Config: fmt.Sprintf(`
						resource "buildkite_pipeline" "pipeline" {
							name = "%s"
							repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
							provider_settings = {
								trigger_mode = "code"
								filter_enabled = true
								filter_condition = "build.branch == 'main'"
							}
						}
					`, pipelineName),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "provider_settings.filter_condition", "build.branch == 'main'"),
					),
				},
			},
		})
	})

	t.Run("creates pipeline with PRIVATE visibility", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				visibility = "PRIVATE"
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PRIVATE"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if string(resp.Pipeline.GetVisibility()) != "PRIVATE" {
								return fmt.Errorf("expected visibility PRIVATE, got %s", resp.Pipeline.GetVisibility())
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("creates pipeline with default visibility when not specified", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PRIVATE"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if string(resp.Pipeline.Visibility) != "PRIVATE" {
								return fmt.Errorf("expected default visibility PRIVATE, got %s", resp.Pipeline.Visibility)
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("rejects invalid visibility values", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				visibility = "INVALID"
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config:      config,
					ExpectError: regexp.MustCompile(`Attribute visibility value must be one of: \["PUBLIC" "PRIVATE"\]`),
				},
			},
		})
	})

	t.Run("creates pipeline with archived = true", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				archived = true
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "true"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if !resp.Pipeline.Archived {
								return fmt.Errorf("expected pipeline to be archived, got archived = false")
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("updates pipeline archived state", func(t *testing.T) {
		pipelineName := testAccResourceName()
		configUnarchived := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				archived = false
			}
		`, pipelineName)
		configArchived := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				archived = true
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: configUnarchived,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "false"),
					),
				},
				{
					Config: configArchived,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "true"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if !resp.Pipeline.Archived {
								return fmt.Errorf("expected pipeline to be archived after update, got archived = false")
							}
							return nil
						},
					),
				},
				{
					Config: configUnarchived,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "false"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if resp.Pipeline.Archived {
								return fmt.Errorf("expected pipeline to be unarchived after update, got archived = true")
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("archives pipeline with provider_settings", func(t *testing.T) {
		// Regression test: archiving must happen after the provider_settings REST
		// PATCH, otherwise the API rejects it with "Cannot update an archived
		// pipeline".
		pipelineName := testAccResourceName()
		configFor := func(archived bool) string {
			return fmt.Sprintf(`
				resource "buildkite_pipeline" "pipeline" {
					name = "%s"
					repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
					archived = %t

					provider_settings = {
						build_branches = true
						build_pull_requests = false
					}
				}
			`, pipelineName, archived)
		}

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: configFor(false),
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "false"),
					),
				},
				{
					Config: configFor(true),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "true"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if !resp.Pipeline.Archived {
								return fmt.Errorf("expected pipeline to be archived, got archived = false")
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("creates archived pipeline with provider_settings", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				archived = true

				provider_settings = {
					build_branches = true
				}
			}
		`, pipelineName)

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "archived", "true"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if !resp.Pipeline.Archived {
								return fmt.Errorf("expected pipeline to be archived, got archived = false")
							}
							return nil
						},
					),
				},
			},
		})
	})
}

// These scenarios depend on the organization's public-pipeline setting, so CI runs
// them with the organization-setting writers rather than with resource-owned tests.
func TestAccBuildkitePipelinePublicVisibility(t *testing.T) {
	t.Run("creates pipeline with PUBLIC visibility", func(t *testing.T) {
		pipelineName := testAccResourceName()
		config := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				visibility = "PUBLIC"
			}
		`, pipelineName)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: config,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PUBLIC"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if string(resp.Pipeline.GetVisibility()) != "PUBLIC" {
								return fmt.Errorf("expected visibility PUBLIC, got %s", resp.Pipeline.GetVisibility())
							}
							return nil
						},
					),
				},
			},
		})
	})

	t.Run("updates pipeline visibility from PRIVATE to PUBLIC", func(t *testing.T) {
		pipelineName := testAccResourceName()
		configPrivate := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				visibility = "PRIVATE"
			}
		`, pipelineName)
		configPublic := fmt.Sprintf(`
			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
				visibility = "PUBLIC"
			}
		`, pipelineName)

		resource.Test(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineDestroyFunc,
			Steps: []resource.TestStep{
				{
					Config: configPrivate,
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PRIVATE"),
					),
				},
				{
					Config: configPublic,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction("buildkite_pipeline.pipeline", plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(
						resource.TestCheckResourceAttr("buildkite_pipeline.pipeline", "visibility", "PUBLIC"),
						func(s *terraform.State) error {
							slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), pipelineName)
							resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
							if err != nil {
								return err
							}
							if string(resp.Pipeline.Visibility) != "PUBLIC" {
								return fmt.Errorf("expected visibility PUBLIC after update, got %s", resp.Pipeline.Visibility)
							}
							return nil
						},
					),
				},
			},
		})
	})
}

// findAndRemoveTeam looks the pipeline up by slug, and state.Slug still holds the slug from the
// pipelineUpdate response at that point, which predates the REST rename. It has to be given
// useSlugValue instead. Getting this wrong is silent: the lookup finds no teams, the old default
// team is never detached, and Update reports success.
func TestPipelineUpdateRemovesTheDefaultTeamByThePostRenameSlug(t *testing.T) {
	t.Parallel()

	const (
		apiSlug    = "renamed-pipeline"
		chosenSlug = "a-chosen-slug"
	)

	server, requests, bodies := newRecordingRetryStub(t,
		// pipelineUpdate
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": %q,
			"defaultBranch": "main", "description": "", "archived": false,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`, apiSlug)},
		// the REST rename succeeds, so the pipeline now answers to chosenSlug
		stubResponse{status: http.StatusOK, body: `{"slug":"a-chosen-slug"}`},
		// getPipelineTeams, whose request body is what this test is about
		stubResponse{status: http.StatusOK, body: `{"data":{"pipeline":{"teams":{
			"edges": [], "pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	prior := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
		"id":              tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":            tftypes.NewValue(tftypes.String, "p"),
		"slug":            tftypes.NewValue(tftypes.String, "original-pipeline"),
		"repository":      tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":           tftypes.NewValue(tftypes.String, "steps: []"),
		"default_team_id": tftypes.NewValue(tftypes.String, "team-id"),
		"archived":        tftypes.NewValue(tftypes.Bool, false),
	})
	// No default_team_id in the plan, which is what sends Update into findAndRemoveTeam.
	planned := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"slug":       tftypes.NewValue(tftypes.String, chosenSlug),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
		"archived":   tftypes.NewValue(tftypes.Bool, false),
	})

	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: planned},
		State:  tfsdk.State{Schema: schema, Raw: prior},
		Config: tfsdk.Config{Schema: schema, Raw: planned},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: prior}}

	p.Update(ctx, req, &resp)

	if got := requests.Load(); got < 3 {
		t.Fatalf("Made %d requests, want the rename and the team lookup to both have run", got)
	}

	var teamLookups []string
	for _, body := range bodies() {
		if strings.Contains(body, "getPipelineTeams") {
			teamLookups = append(teamLookups, body)
		}
	}
	if len(teamLookups) == 0 {
		t.Fatalf("No getPipelineTeams request was made; bodies were %v", bodies())
	}
	for _, lookup := range teamLookups {
		if !strings.Contains(lookup, "test-org/"+chosenSlug) {
			t.Errorf("getPipelineTeams asked for the wrong pipeline: %s\nwant the post-rename slug %q", lookup, chosenSlug)
		}
	}
}

// SUP-9011: pipelineUpdate can generate the slug from any name it is sent, so with a custom slug
// the name has to go to REST together with the slug. Sending it to pipelineUpdate as well puts the
// pipeline on the generated slug until the REST call restores it, and a job accepted in between
// keeps the wrong BUILDKITE_PIPELINE_SLUG. The slug ends up right either way, so only the
// requests show the difference.
func TestPipelineUpdateSendsTheNameWithTheCustomSlug(t *testing.T) {
	t.Parallel()

	const (
		priorName  = "original--pipeline"
		customSlug = "original--pipeline"
	)

	tests := []struct {
		name        string
		plannedName string
		slug        tftypes.Value
		// The name each request carries, or "" when it must not carry one.
		wantGraphQLName string
		wantRESTName    string
	}{
		{
			name:         "custom slug without a rename",
			plannedName:  priorName,
			slug:         tftypes.NewValue(tftypes.String, customSlug),
			wantRESTName: priorName,
		},
		{
			name:         "custom slug with a rename",
			plannedName:  "renamed--pipeline",
			slug:         tftypes.NewValue(tftypes.String, customSlug),
			wantRESTName: "renamed--pipeline",
		},
		{
			// Without a custom slug the API generates it from the name, so there is nothing to keep.
			name:            "rename without a custom slug",
			plannedName:     "renamed--pipeline",
			slug:            tftypes.NewValue(tftypes.String, nil),
			wantGraphQLName: "renamed--pipeline",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			server, _, bodies := newRecordingRetryStub(t,
				stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipelineUpdate":{"pipeline":{
					"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": %q, "slug": %q,
					"defaultBranch": "main", "description": "", "archived": false,
					"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
					"tags": [], "teams": {"edges": []}
				}}}}`, priorName, customSlug)},
				stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"slug":%q}`, customSlug)},
			)
			defer server.Close()

			p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

			ctx := t.Context()
			schema := resourceSchema(ctx, t, p)

			prior := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
				"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
				"name":       tftypes.NewValue(tftypes.String, priorName),
				"slug":       tftypes.NewValue(tftypes.String, customSlug),
				"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
				"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
				"archived":   tftypes.NewValue(tftypes.Bool, false),
			})
			planned := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
				"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
				"name":       tftypes.NewValue(tftypes.String, testCase.plannedName),
				"slug":       testCase.slug,
				"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
				"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
				"archived":   tftypes.NewValue(tftypes.Bool, false),
			})

			req := fwresource.UpdateRequest{
				Plan:   tfsdk.Plan{Schema: schema, Raw: planned},
				State:  tfsdk.State{Schema: schema, Raw: prior},
				Config: tfsdk.Config{Schema: schema, Raw: planned},
			}
			resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: prior}}

			p.Update(ctx, req, &resp)

			var graphQLName, restName string
			var sawGraphQL, sawREST bool
			for _, recorded := range bodies() {
				path, body, _ := strings.Cut(recorded, " ")
				if strings.Contains(body, "updatePipeline") {
					sawGraphQL = true
					var request struct {
						Variables struct {
							Input map[string]any `json:"input"`
						} `json:"variables"`
					}
					if err := json.Unmarshal([]byte(body), &request); err != nil {
						t.Fatalf("Decoding the pipelineUpdate request: %v", err)
					}
					graphQLName, _ = request.Variables.Input["name"].(string)
				} else if strings.HasPrefix(path, "/v2/organizations/") {
					sawREST = true
					var request map[string]any
					if err := json.Unmarshal([]byte(body), &request); err != nil {
						t.Fatalf("Decoding the REST request: %v", err)
					}
					restName, _ = request["name"].(string)
				}
			}

			if !sawGraphQL {
				t.Fatalf("No pipelineUpdate request was made; bodies were %v", bodies())
			}
			if graphQLName != testCase.wantGraphQLName {
				t.Errorf("pipelineUpdate sent name %q, want %q", graphQLName, testCase.wantGraphQLName)
			}
			if sawREST != (testCase.wantRESTName != "") {
				t.Errorf("REST request made = %v, want %v; bodies were %v", sawREST, testCase.wantRESTName != "", bodies())
			}
			if restName != testCase.wantRESTName {
				t.Errorf("REST request sent name %q, want %q", restName, testCase.wantRESTName)
			}
		})
	}
}

// Regression test: the initial pipeline read only fetches the first 5 teams (PipelineFields'
// teams(first: 5)). When the configured default_team_id isn't among those first 5 and the
// pipeline has more teams, Read pages forward with getPipelineTeams - which previously queried
// using the bare pipeline slug instead of "org-slug/pipeline-slug", a shape the API rejects.
func TestPipelineReadFindsTheDefaultTeamPastTheFirstPage(t *testing.T) {
	t.Parallel()

	const (
		pipelineSlug  = "demo-deploy"
		defaultTeamID = "team-6"
		cursor        = "cursor-1"
	)

	var firstPageEdges []string
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("team-%d", i)
		firstPageEdges = append(firstPageEdges, fmt.Sprintf(
			`{"cursor":%q,"node":{"id":"tp-%s","accessLevel":"MANAGE_BUILD_AND_READ","team":{"id":%q}}}`,
			id, id, id,
		))
	}

	server, requests, bodies := newRecordingRetryStub(t,
		// getNode(pipeline), returning the first page of 5 teams, none of which is the default,
		// plus a next page to follow.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"node":{
			"__typename": "Pipeline", "id": "pipeline-id", "pipelineUuid": "pipeline-uuid",
			"name": "demo_deploy", "slug": %q, "defaultBranch": "main", "description": "",
			"archived": false, "repository": {"url": "git@github.com:org/repo.git"},
			"steps": {"yaml": "steps: []"}, "tags": [],
			"teams": {"edges": [%s], "pageInfo": {"hasNextPage": true, "endCursor": %q}}
		}}}`, pipelineSlug, strings.Join(firstPageEdges, ","), cursor)},
		// getNode(team), confirming the configured default team exists globally.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"node":{
			"__typename": "Team", "id": %q, "uuid": "team-uuid", "name": "Deploy team"
		}}}`, defaultTeamID)},
		// getPipelineTeams, the second page - the request this test is about.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipeline":{"teams":{
			"edges": [{"cursor":"c6","node":{"id":"tp-6","accessLevel":"MANAGE_BUILD_AND_READ","team":{"id":%q}}}],
			"pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`, defaultTeamID)},
		// The recursive retry re-runs the whole candidate check, including a second
		// getNode(team) existence check.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"node":{
			"__typename": "Team", "id": %q, "uuid": "team-uuid", "name": "Deploy team"
		}}}`, defaultTeamID)},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	state := tfsdk.State{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
		"id":              tftypes.NewValue(tftypes.String, "pipeline-id"),
		"slug":            tftypes.NewValue(tftypes.String, pipelineSlug),
		"default_team_id": tftypes.NewValue(tftypes.String, defaultTeamID),
		"archived":        tftypes.NewValue(tftypes.Bool, false),
	})}

	resp := fwresource.ReadResponse{State: state}
	p.Read(ctx, fwresource.ReadRequest{State: state}, &resp)

	if got := requests.Load(); got < 4 {
		t.Fatalf("Made %d requests, want the pipeline read, the team check and the paged team lookup to all have run", got)
	}

	var teamLookups []string
	for _, body := range bodies() {
		if strings.Contains(body, "getPipelineTeams") {
			teamLookups = append(teamLookups, body)
		}
	}
	if len(teamLookups) == 0 {
		t.Fatalf("No getPipelineTeams request was made; bodies were %v", bodies())
	}
	for _, lookup := range teamLookups {
		if !strings.Contains(lookup, "test-org/"+pipelineSlug) {
			t.Errorf("getPipelineTeams asked for the wrong pipeline: %s\nwant the qualified slug %q", lookup, "test-org/"+pipelineSlug)
		}
	}

	if resp.Diagnostics.HasError() {
		t.Fatalf("Read() diagnostics = %v", resp.Diagnostics)
	}

	var out pipelineResourceModel
	resp.Diagnostics.Append(resp.State.Get(ctx, &out)...)
	if resp.Diagnostics.HasError() {
		t.Fatalf("State.Get() diagnostics = %v", resp.Diagnostics)
	}
	if out.DefaultTeamId.ValueString() != defaultTeamID {
		t.Errorf("default_team_id = %q, want %q", out.DefaultTeamId.ValueString(), defaultTeamID)
	}
}

// From the moment the pipeline exists, every path out of Create has to record it. A pipeline left
// out of state is not merely re-planned: it is orphaned in Buildkite with nothing pointing at it,
// and the next apply tries to create a second one.
func TestPipelineCreatePersistsStateWhenALaterStepFails(t *testing.T) {
	t.Parallel()

	const (
		pipelineName = "a-new-pipeline"
		apiSlug      = "a-new-pipeline"
		chosenSlug   = "a-chosen-slug"
	)

	pipelineCreated := stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipelineCreate":{"pipeline":{
		"id": "pipeline-id",
		"pipelineUuid": "pipeline-uuid",
		"name": %q,
		"slug": %q,
		"defaultBranch": "main",
		"description": "",
		"repository": {"url": "git@github.com:org/repo.git"},
		"steps": {"yaml": "steps: []"},
		"tags": [],
		"teams": {"edges": []}
	}}}}`, pipelineName, apiSlug)}

	tests := []struct {
		name string
		plan map[string]tftypes.Value
		// Responses the pipeline mutation and the failure below, for steps that have to apply first.
		beforeFailure []stubResponse
		failure       stubResponse
		wantErr       string
		// The slug the pipeline answers to once the dust settles, which is what every later REST
		// call builds its URL from.
		wantSlug string
	}{
		{
			// The rename is the first thing Create does after the pipeline exists.
			name:     "slug rename over REST",
			plan:     map[string]tftypes.Value{"slug": tftypes.NewValue(tftypes.String, "a-chosen-slug")},
			failure:  stubResponse{status: http.StatusInternalServerError, body: `{"message":"rename failed"}`},
			wantErr:  "Unable to set pipeline slug from REST",
			wantSlug: apiSlug,
		},
		{
			// Archiving is the last, and it runs after every other step has already applied.
			name:     "archive",
			plan:     map[string]tftypes.Value{"archived": tftypes.NewValue(tftypes.Bool, true)},
			failure:  stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"archive exploded"}]}`},
			wantErr:  "Unable to archive pipeline",
			wantSlug: apiSlug,
		},
		{
			// The rename applies and a later step fails, which is the only case where the chosen slug
			// is what state has to name. Without it nothing pins the slug the defer records, and the
			// next apply PATCHes a URL the pipeline stopped answering to.
			name: "archive after the slug rename applied",
			plan: map[string]tftypes.Value{
				"slug":     tftypes.NewValue(tftypes.String, chosenSlug),
				"archived": tftypes.NewValue(tftypes.Bool, true),
			},
			beforeFailure: []stubResponse{{status: http.StatusOK, body: fmt.Sprintf(`{"slug":%q}`, chosenSlug)}},
			failure:       stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"archive exploded"}]}`},
			wantErr:       "Unable to archive pipeline",
			wantSlug:      chosenSlug,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			responses := append([]stubResponse{pipelineCreated}, testCase.beforeFailure...)
			server, requests := newRetryStub(t, append(responses, testCase.failure)...)
			defer server.Close()

			client := newRetryTestClient(t, server.URL, 0, time.Millisecond)
			// Primed so the organization lookup does not consume a stubbed response of its own.
			orgID := "organization-id"
			client.organizationId = &orgID
			p := &pipelineResource{client: client}

			ctx := t.Context()
			schema := resourceSchema(ctx, t, p)

			planned := map[string]tftypes.Value{
				"name":       tftypes.NewValue(tftypes.String, pipelineName),
				"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
				"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
				"archived":   tftypes.NewValue(tftypes.Bool, false),
			}
			for name, value := range testCase.plan {
				planned[name] = value
			}
			raw := nullObjectWith(ctx, t, schema.Type(), planned)

			req := fwresource.CreateRequest{
				Plan:   tfsdk.Plan{Schema: schema, Raw: raw},
				Config: tfsdk.Config{Schema: schema, Raw: raw},
			}
			resp := fwresource.CreateResponse{State: tfsdk.State{Schema: schema, Raw: tftypes.NewValue(schema.Type().TerraformType(ctx), nil)}}

			p.Create(ctx, req, &resp)

			if got := requests.Load(); got < int64(len(responses)+1) {
				t.Fatalf("Made %d requests, want %d: every step before the failure has to have applied", got, len(responses)+1)
			}
			if !diagnosticsContain(resp.Diagnostics, testCase.wantErr) {
				t.Fatalf("Create() diagnostics = %v, want %q", resp.Diagnostics, testCase.wantErr)
			}

			var persisted pipelineResourceModel
			if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
				t.Fatalf("Reading the persisted state = %v", diags)
			}
			if got := persisted.Id.ValueString(); got != "pipeline-id" {
				t.Errorf("Persisted id = %q, want %q: without it the pipeline is orphaned and the next apply creates a second one", got, "pipeline-id")
			}
			if got := persisted.Slug.ValueString(); got != testCase.wantSlug {
				t.Errorf("Persisted slug = %q, want %q: every later REST call builds its URL from this", got, testCase.wantSlug)
			}
		})
	}
}

// Update applies the pipeline mutation before several REST and GraphQL steps that can each fail.
// Terraform accepts state that differs from the plan when the provider also returns an error, and
// persisting it there is the only thing between a failure in a later step and losing every field
// the mutation changed.
func TestPipelineUpdatePersistsStateWhenALaterStepFails(t *testing.T) {
	t.Parallel()

	const (
		priorName   = "original-pipeline"
		updatedName = "renamed-pipeline"
		apiSlug     = "renamed-pipeline"
		chosenSlug  = "a-chosen-slug"
	)

	// The pipelineUpdate mutation, which every case below needs to succeed before it can fail at
	// something later. It renames the pipeline only when it is sent the name, which it is not when
	// a custom slug is configured.
	mutationApplied := func(name string) stubResponse {
		return stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipelineUpdate":{"pipeline":{
		"id": "pipeline-id",
		"pipelineUuid": "pipeline-uuid",
		"name": %q,
		"slug": %q,
		"defaultBranch": "main",
		"description": "",
		"repository": {"url": "git@github.com:org/repo.git"},
		"steps": {"yaml": "steps: []"},
		"tags": [],
		"teams": {"edges": []}
	}}}}`, name, apiSlug)}
	}

	tests := []struct {
		name string
		// Attributes to add to the plan and config on top of the shared ones below.
		plan   map[string]tftypes.Value
		config map[string]tftypes.Value
		// Responses between the pipeline mutation and the failure, for steps that have to apply first.
		beforeFailure []stubResponse
		failure       stubResponse
		wantErr       string
		wantSlug      string
		// The name the pipeline has after the failure, when it is not the planned name.
		wantName string
	}{
		{
			// A default team in state and none in the plan sends Update into findAndRemoveTeam, which
			// pages on plain GraphQL. A GraphQL error in a 200 body is non-retryable, so it fails at once.
			name:     "default team removal",
			failure:  stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"team lookup exploded"}]}`},
			wantErr:  "Could not remove default team",
			wantSlug: apiSlug,
		},
		{
			// archived is synced to the plan before any of the steps below run, so a step failing
			// between there and the archive mutation must not persist the archived state. Nothing
			// corrects it afterwards: Read refreshes archived from the API, but under -refresh=false
			// the next plan sees archived true -> true, shows no diff, and the pipeline is never
			// archived.
			name:     "archive requested but an earlier step fails",
			plan:     map[string]tftypes.Value{"archived": tftypes.NewValue(tftypes.Bool, true)},
			failure:  stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"team lookup exploded"}]}`},
			wantErr:  "Could not remove default team",
			wantSlug: apiSlug,
		},
		{
			// A different default team in the plan attaches the new one before detaching the old.
			name:     "default team replacement",
			plan:     map[string]tftypes.Value{"default_team_id": tftypes.NewValue(tftypes.String, "new-team-id")},
			failure:  stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"team attach exploded"}]}`},
			wantErr:  "Could not attach new default team to pipeline",
			wantSlug: apiSlug,
		},
		{
			// The last REST step before the archive mutation, and the one furthest from the pipeline
			// mutation whose result has to survive.
			name: "github webhooks over REST",
			plan: map[string]tftypes.Value{
				"github_webhooks_enabled": tftypes.NewValue(tftypes.Bool, true),
				// Unchanged, so neither team branch runs and the webhook call is what fails.
				"default_team_id": tftypes.NewValue(tftypes.String, "team-id"),
			},
			failure:  stubResponse{status: http.StatusInternalServerError, body: `{"message":"webhook update failed"}`},
			wantErr:  "Unable to set pipeline GitHub webhooks",
			wantSlug: apiSlug,
		},
		{
			// A configured slug renames the pipeline over REST. That call sits between the mutation and
			// everything else, so it is the earliest point at which the update can be lost.
			name:    "slug rename over REST",
			plan:    map[string]tftypes.Value{"slug": tftypes.NewValue(tftypes.String, chosenSlug)},
			config:  map[string]tftypes.Value{"slug": tftypes.NewValue(tftypes.String, chosenSlug)},
			failure: stubResponse{status: http.StatusInternalServerError, body: `{"message":"rename failed"}`},
			wantErr: "Unable to set pipeline name and slug from REST",
			// The rename did not apply, so the pipeline still has the name and slug the mutation returned.
			wantSlug: apiSlug,
			wantName: priorName,
		},
		{
			// The rename applies and a later step fails, which is the only case where the chosen slug
			// is what state has to name. Every case above expects the slug the mutation returned,
			// which setPipelineModel writes anyway, so none of them pins what the defer records.
			name:          "default team removal after the slug rename applied",
			plan:          map[string]tftypes.Value{"slug": tftypes.NewValue(tftypes.String, chosenSlug)},
			config:        map[string]tftypes.Value{"slug": tftypes.NewValue(tftypes.String, chosenSlug)},
			beforeFailure: []stubResponse{{status: http.StatusOK, body: fmt.Sprintf(`{"slug":%q}`, chosenSlug)}},
			failure:       stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"team lookup exploded"}]}`},
			wantErr:       "Could not remove default team",
			wantSlug:      chosenSlug,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			// With a custom slug the name only goes to REST, so the mutation leaves it unchanged.
			mutationName := updatedName
			if _, ok := testCase.config["slug"]; ok {
				mutationName = priorName
			}
			wantName := updatedName
			if testCase.wantName != "" {
				wantName = testCase.wantName
			}

			responses := append([]stubResponse{mutationApplied(mutationName)}, testCase.beforeFailure...)
			server, requests := newRetryStub(t, append(responses, testCase.failure)...)
			defer server.Close()

			p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

			ctx := t.Context()
			schema := resourceSchema(ctx, t, p)

			priorState := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
				"id":              tftypes.NewValue(tftypes.String, "pipeline-id"),
				"name":            tftypes.NewValue(tftypes.String, priorName),
				"slug":            tftypes.NewValue(tftypes.String, priorName),
				"repository":      tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
				"steps":           tftypes.NewValue(tftypes.String, "steps: []"),
				"default_team_id": tftypes.NewValue(tftypes.String, "team-id"),
				"archived":        tftypes.NewValue(tftypes.Bool, false),
			})

			planned := map[string]tftypes.Value{
				"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
				"name":       tftypes.NewValue(tftypes.String, updatedName),
				"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
				"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
				"archived":   tftypes.NewValue(tftypes.Bool, false),
			}
			for name, value := range testCase.plan {
				planned[name] = value
			}
			configured := maps.Clone(planned)
			for name, value := range testCase.config {
				configured[name] = value
			}

			req := fwresource.UpdateRequest{
				Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
				State:  tfsdk.State{Schema: schema, Raw: priorState},
				Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), configured)},
			}
			resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorState}}

			p.Update(ctx, req, &resp)

			if got := requests.Load(); got < int64(len(responses)+1) {
				t.Fatalf("Made %d requests, want %d: every step before the failure has to have applied", got, len(responses)+1)
			}
			// resp.Private is nil here because only the framework can build one, which adds an
			// unrelated diagnostic; assert on the failure this case is about rather than the count.
			if !diagnosticsContain(resp.Diagnostics, testCase.wantErr) {
				t.Fatalf("Update() diagnostics = %v, want %q", resp.Diagnostics, testCase.wantErr)
			}

			var persisted pipelineResourceModel
			if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
				t.Fatalf("Reading the persisted state = %v", diags)
			}
			if got := persisted.Name.ValueString(); got != wantName {
				t.Errorf("Persisted name = %q, want %q: recording a rename that did not apply, or dropping one that did, leaves state wrong", got, wantName)
			}
			if got := persisted.Slug.ValueString(); got != testCase.wantSlug {
				t.Errorf("Persisted slug = %q, want %q", got, testCase.wantSlug)
			}
			// The pipeline is only archived by the mutation at the end of Update, so every case here
			// leaves it unarchived no matter what the plan asked for.
			if persisted.Archived.ValueBool() {
				t.Error("Persisted archived = true, want false: the archive mutation never ran")
			}
		})
	}
}

// Update attaches the new default team before detaching the old one, so both are attached until
// findAndRemoveTeam succeeds. Recording the new team before that point is worse than recording
// nothing: the next plan compares the config against it, finds no diff, and never retries the
// detach, while Read only checks that the recorded team is still attached and so never notices the
// old one. The old team keeps MANAGE_BUILD_AND_READ on the pipeline with nothing left to show it.
func TestPipelineUpdateKeepsThePreviousDefaultTeamWhenTheDetachFails(t *testing.T) {
	t.Parallel()

	const (
		previousTeamID = "team-id"
		newTeamID      = "new-team-id"
	)

	server, requests := newRetryStub(t,
		// pipelineUpdate applies.
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": "p",
			"defaultBranch": "main", "description": "", "archived": false,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`},
		// The new team is attached.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"teamPipelineCreate":{"teamPipelineEdge":{"node":{
			"id": "team-pipeline-id", "uuid": "team-pipeline-uuid", "pipelineAccessLevel": "MANAGE_BUILD_AND_READ",
			"team": {"id": %q}, "pipeline": {"id": "pipeline-id"}
		}}}}}`, newTeamID)},
		// Detaching the old one does not. A GraphQL error in a 200 body is non-retryable.
		stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"team lookup exploded"}]}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	prior := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
		"id":              tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":            tftypes.NewValue(tftypes.String, "p"),
		"slug":            tftypes.NewValue(tftypes.String, "p"),
		"repository":      tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":           tftypes.NewValue(tftypes.String, "steps: []"),
		"default_team_id": tftypes.NewValue(tftypes.String, previousTeamID),
		"archived":        tftypes.NewValue(tftypes.Bool, false),
	})
	planned := nullObjectWith(ctx, t, schema.Type(), map[string]tftypes.Value{
		"id":              tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":            tftypes.NewValue(tftypes.String, "p"),
		"repository":      tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":           tftypes.NewValue(tftypes.String, "steps: []"),
		"default_team_id": tftypes.NewValue(tftypes.String, newTeamID),
		"archived":        tftypes.NewValue(tftypes.Bool, false),
	})

	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: planned},
		State:  tfsdk.State{Schema: schema, Raw: prior},
		Config: tfsdk.Config{Schema: schema, Raw: planned},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: prior}}

	p.Update(ctx, req, &resp)

	if got := requests.Load(); got < 3 {
		t.Fatalf("Made %d requests, want the new team to have been attached before the detach failed", got)
	}
	if !diagnosticsContain(resp.Diagnostics, "Could not remove previous default team") {
		t.Fatalf("Update() diagnostics = %v, want the detach failure reported", resp.Diagnostics)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if got := persisted.Name.ValueString(); got != "p" {
		t.Errorf("Persisted name = %q, want %q: the pipeline mutation still applied", got, "p")
	}
	if got := persisted.DefaultTeamId.ValueString(); got != previousTeamID {
		t.Errorf("Persisted default_team_id = %q, want %q: the old team is still attached, so the next plan has to retry the detach", got, previousTeamID)
	}
}

// Unarchiving is the first mutation Update applies, and the pipeline mutation after it can still
// fail. Returning without recording the unarchive leaves state calling the pipeline archived while
// it is live and accepting builds, and under -refresh=false nothing corrects that before the next
// plan re-runs the unarchive against a pipeline that is no longer archived.
func TestPipelineUpdatePersistsTheUnarchiveWhenTheMutationFails(t *testing.T) {
	t.Parallel()

	server, requests := newRetryStub(t,
		// pipelineUnarchive applies.
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUnarchive":{"clientMutationId":""}}}`},
		// updatePipeline does not. A GraphQL error in a 200 body is non-retryable.
		stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"pipeline update exploded"}]}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	shared := map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
	}
	prior := map[string]tftypes.Value{
		"slug":     tftypes.NewValue(tftypes.String, "p"),
		"archived": tftypes.NewValue(tftypes.Bool, true),
	}
	planned := map[string]tftypes.Value{"archived": tftypes.NewValue(tftypes.Bool, false)}
	maps.Copy(prior, shared)
	maps.Copy(planned, shared)

	priorRaw := nullObjectWith(ctx, t, schema.Type(), prior)
	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
		State:  tfsdk.State{Schema: schema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorRaw}}

	p.Update(ctx, req, &resp)

	if got := requests.Load(); got < 2 {
		t.Fatalf("Made %d requests, want the unarchive to have applied before the failure", got)
	}
	if !diagnosticsContain(resp.Diagnostics, "Unable to update Pipeline") {
		t.Fatalf("Update() diagnostics = %v, want the pipeline mutation failure reported", resp.Diagnostics)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if persisted.Archived.ValueBool() {
		t.Error("Persisted archived = true, want false: the unarchive applied, so state has to say so")
	}
	if got := persisted.Slug.ValueString(); got != "p" {
		t.Errorf("Persisted slug = %q, want %q: the rename never ran", got, "p")
	}
}

// archived was added to this resource without bumping the schema version, so state written before
// it existed has no archived key and decodes as null rather than false. Update reads that null
// before the pipeline mutation and restores it afterwards, so a successful update would persist a
// null over a value the API reports as false. Terraform rejects that: the plan carries false from
// the attribute's static default, and a state that disagrees with a known planned value fails the
// apply with "Provider produced inconsistent result after apply". Only a refresh repairs the null,
// so under -refresh=false every apply fails until one runs.
func TestPipelineUpdateNormalisesANullArchivedFromOlderState(t *testing.T) {
	t.Parallel()

	server, requests := newRetryStub(t,
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": "p",
			"defaultBranch": "main", "description": "", "archived": false,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	shared := map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"slug":       tftypes.NewValue(tftypes.String, "p"),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
	}
	// archived deliberately absent, which is what pre-attribute state decodes to.
	prior := map[string]tftypes.Value{}
	// The plan always has it known, because the schema defaults it.
	planned := map[string]tftypes.Value{"archived": tftypes.NewValue(tftypes.Bool, false)}
	maps.Copy(prior, shared)
	maps.Copy(planned, shared)

	priorRaw := nullObjectWith(ctx, t, schema.Type(), prior)
	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
		State:  tfsdk.State{Schema: schema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorRaw}}

	p.Update(ctx, req, &resp)

	if got := requests.Load(); got < 1 {
		t.Fatalf("Made %d requests, want the pipeline mutation to have run", got)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if persisted.Archived.IsNull() {
		t.Error("Persisted archived is null, want false: Terraform rejects a state that disagrees with a known planned value")
	}
	if persisted.Archived.ValueBool() {
		t.Error("Persisted archived = true, want false: nothing archived the pipeline")
	}
}

// The null above is settled from the update response rather than from the attribute's default,
// because the two disagree when the pipeline was archived outside Terraform. The update fails
// against an archived pipeline, so nothing here establishes it is unarchived, and recording false
// anyway would match the planned default and leave the next -refresh=false plan with no drift to
// unarchive it from.
func TestPipelineUpdateLeavesANullArchivedAloneWhenTheUpdateFails(t *testing.T) {
	t.Parallel()

	server, _ := newRetryStub(t,
		stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"This pipeline is archived and cannot be updated"}]}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	shared := map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"slug":       tftypes.NewValue(tftypes.String, "p"),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
	}
	// archived deliberately absent, which is what pre-attribute state decodes to.
	prior := map[string]tftypes.Value{}
	planned := map[string]tftypes.Value{"archived": tftypes.NewValue(tftypes.Bool, false)}
	maps.Copy(prior, shared)
	maps.Copy(planned, shared)

	priorRaw := nullObjectWith(ctx, t, schema.Type(), prior)
	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
		State:  tfsdk.State{Schema: schema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorRaw}}

	p.Update(ctx, req, &resp)

	if !diagnosticsContain(resp.Diagnostics, "Unable to update Pipeline") {
		t.Fatalf("Update() diagnostics = %v, want the update against an archived pipeline to have failed", resp.Diagnostics)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if !persisted.Archived.IsNull() {
		t.Errorf("Persisted archived = %v, want null: nothing read the remote, so there is no value to record", persisted.Archived)
	}
}

// The same legacy null, but the pipeline really is unarchived. The response says so, so it settles
// the null and the apply can succeed: leaving it null here would fail the apply outright, because
// Terraform rejects a state that disagrees with a known planned value.
func TestPipelineUpdateSettlesANullArchivedFromAnArchivedRemote(t *testing.T) {
	t.Parallel()

	server, _ := newRetryStub(t,
		// The remote is archived, and the update happens to be accepted anyway.
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": "p",
			"defaultBranch": "main", "description": "", "archived": true,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	shared := map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"slug":       tftypes.NewValue(tftypes.String, "p"),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
	}
	prior := map[string]tftypes.Value{}
	planned := map[string]tftypes.Value{"archived": tftypes.NewValue(tftypes.Bool, false)}
	maps.Copy(prior, shared)
	maps.Copy(planned, shared)

	priorRaw := nullObjectWith(ctx, t, schema.Type(), prior)
	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
		State:  tfsdk.State{Schema: schema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorRaw}}

	p.Update(ctx, req, &resp)

	var persisted pipelineResourceModel
	if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if persisted.Archived.IsNull() {
		t.Fatal("Persisted archived is null, want true: the response settled it")
	}
	if !persisted.Archived.ValueBool() {
		t.Error("Persisted archived = false, want true: the remote is archived, so the next plan has drift to unarchive it from")
	}
}

// The recovery this resource records has to be reachable. When a detach fails, Update deliberately
// keeps the previous team in state so the next plan still shows a diff. That next apply re-attaches
// the new team, which is already attached from the run before, and createTeamPipeline rejects that
// (resource_pipeline_team.go handles the same error for the same reason). Failing there strands the
// pipeline with both teams attached and no way forward: Read keeps the recorded team while it is
// still attached, so no refresh clears it either. The attach has to be idempotent so the detach
// this apply exists to retry is actually reached.
func TestPipelineUpdateRetriesTheDetachWhenTheNewTeamIsAlreadyAttached(t *testing.T) {
	t.Parallel()

	const (
		previousTeamID = "team-id"
		newTeamID      = "new-team-id"
	)

	server, requests := newRetryStub(t,
		// pipelineUpdate applies.
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": "p",
			"defaultBranch": "main", "description": "", "archived": false,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`},
		// The new team was attached by the previous, partly failed apply.
		stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"This pipeline has already been added to this team"}]}`},
		// getPipelineTeams for the access level check, reached only if the attach stopped being
		// fatal. Both teams are listed, which is what the previous apply left behind, and the new
		// one already has the access that apply gave it.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipeline":{"teams":{
			"edges": [
				{"node": {"id": "team-pipeline-id", "accessLevel": "MANAGE_BUILD_AND_READ", "team": {"id": %q}}},
				{"node": {"id": "new-team-pipeline-id", "accessLevel": "MANAGE_BUILD_AND_READ", "team": {"id": %q}}}
			],
			"pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`, previousTeamID, newTeamID)},
		// getPipelineTeams again, so findAndRemoveTeam has an edge to delete.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipeline":{"teams":{
			"edges": [{"node": {"id": "team-pipeline-id", "accessLevel": "MANAGE_BUILD_AND_READ", "team": {"id": %q}}}],
			"pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`, previousTeamID)},
		// teamPipelineDelete for the previous owner.
		stubResponse{status: http.StatusOK, body: `{"data":{"teamPipelineDelete":{"team":{"id":"team-id"}}}}`},
	)
	defer server.Close()

	p := &pipelineResource{client: newRetryTestClient(t, server.URL, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	shared := map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
		"archived":   tftypes.NewValue(tftypes.Bool, false),
	}
	prior := map[string]tftypes.Value{
		"slug":            tftypes.NewValue(tftypes.String, "p"),
		"default_team_id": tftypes.NewValue(tftypes.String, previousTeamID),
	}
	planned := map[string]tftypes.Value{"default_team_id": tftypes.NewValue(tftypes.String, newTeamID)}
	maps.Copy(prior, shared)
	maps.Copy(planned, shared)

	priorRaw := nullObjectWith(ctx, t, schema.Type(), prior)
	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
		State:  tfsdk.State{Schema: schema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorRaw}}

	p.Update(ctx, req, &resp)

	if diagnosticsContain(resp.Diagnostics, "Could not attach new default team to pipeline") {
		t.Fatalf("Update() failed on an attach that had already applied, so the detach it exists to retry was never reached: %v", resp.Diagnostics)
	}
	if diagnosticsContain(resp.Diagnostics, "Could not remove previous default team") {
		t.Fatalf("Update() diagnostics = %v, want the detach to have succeeded", resp.Diagnostics)
	}
	if got := requests.Load(); got < 5 {
		t.Fatalf("Made %d requests, want the detach to have been attempted after the duplicate attach", got)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(ctx, &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if got := persisted.DefaultTeamId.ValueString(); got != newTeamID {
		t.Errorf("Persisted default_team_id = %q, want %q: the detach succeeded, so the swap is complete", got, newTeamID)
	}
}

func TestPipelineUpdateRaisesTheAccessOfATeamAttachedOutsideTheResource(t *testing.T) {
	t.Parallel()

	const (
		previousTeamID = "team-id"
		newTeamID      = "new-team-id"
	)

	server, requests := newRetryStub(t,
		// pipelineUpdate applies.
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": "p",
			"defaultBranch": "main", "description": "", "archived": false,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`},
		// The new team is already attached, but by buildkite_pipeline_team or the web UI rather
		// than by a previous run of this method, so it carries whatever access that gave it.
		stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"This pipeline has already been added to this team"}]}`},
		// getPipelineTeams for the access level check.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipeline":{"teams":{
			"edges": [
				{"node": {"id": "team-pipeline-id", "accessLevel": "MANAGE_BUILD_AND_READ", "team": {"id": %q}}},
				{"node": {"id": "new-team-pipeline-id", "accessLevel": "READ_ONLY", "team": {"id": %q}}}
			],
			"pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`, previousTeamID, newTeamID)},
		// teamPipelineUpdate raising the new team to full access.
		stubResponse{status: http.StatusOK, body: `{"data":{"teamPipelineUpdate":{"teamPipeline":{
			"id": "new-team-pipeline-id", "uuid": "new-team-pipeline-uuid",
			"pipelineAccessLevel": "MANAGE_BUILD_AND_READ",
			"team": {"id": "new-team-id"}, "pipeline": {"id": "pipeline-id"}
		}}}}`},
		// getPipelineTeams again, so findAndRemoveTeam has an edge to delete.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipeline":{"teams":{
			"edges": [{"node": {"id": "team-pipeline-id", "accessLevel": "MANAGE_BUILD_AND_READ", "team": {"id": %q}}}],
			"pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`, previousTeamID)},
		// teamPipelineDelete for the previous owner.
		stubResponse{status: http.StatusOK, body: `{"data":{"teamPipelineDelete":{"team":{"id":"team-id"}}}}`},
	)
	defer server.Close()

	resp := updateWithDefaultTeamSwap(t, server.URL, previousTeamID, newTeamID)

	if diagnosticsContain(resp.Diagnostics, "Could not attach new default team to pipeline") {
		t.Fatalf("Update() diagnostics = %v, want the already attached team to have been raised rather than rejected", resp.Diagnostics)
	}
	if diagnosticsContain(resp.Diagnostics, "Could not remove previous default team") {
		t.Fatalf("Update() diagnostics = %v, want the detach to have succeeded", resp.Diagnostics)
	}
	// Six requests means teamPipelineUpdate ran: without it the detach and delete would land on
	// requests four and five, and the pipeline would keep a read-only default team.
	if got := requests.Load(); got != 6 {
		t.Fatalf("Made %d requests, want 6: the existing edge has to be raised to full access before the previous team is detached", got)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(t.Context(), &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if got := persisted.DefaultTeamId.ValueString(); got != newTeamID {
		t.Errorf("Persisted default_team_id = %q, want %q: the swap completed", got, newTeamID)
	}
}

func TestPipelineUpdateFailsWhenTheDuplicateTeamIsNotActuallyAttached(t *testing.T) {
	t.Parallel()

	const (
		previousTeamID = "team-id"
		newTeamID      = "new-team-id"
	)

	server, _ := newRetryStub(t,
		// pipelineUpdate applies.
		stubResponse{status: http.StatusOK, body: `{"data":{"pipelineUpdate":{"pipeline":{
			"id": "pipeline-id", "pipelineUuid": "pipeline-uuid", "name": "p", "slug": "p",
			"defaultBranch": "main", "description": "", "archived": false,
			"repository": {"url": "git@github.com:org/repo.git"}, "steps": {"yaml": "steps: []"},
			"tags": [], "teams": {"edges": []}
		}}}}`},
		stubResponse{status: http.StatusOK, body: `{"errors":[{"message":"This pipeline has already been added to this team"}]}`},
		// The team the attach claimed already existed is nowhere on the pipeline.
		stubResponse{status: http.StatusOK, body: fmt.Sprintf(`{"data":{"pipeline":{"teams":{
			"edges": [{"node": {"id": "team-pipeline-id", "accessLevel": "MANAGE_BUILD_AND_READ", "team": {"id": %q}}}],
			"pageInfo": {"hasNextPage": false, "endCursor": ""}
		}}}}`, previousTeamID)},
	)
	defer server.Close()

	resp := updateWithDefaultTeamSwap(t, server.URL, previousTeamID, newTeamID)

	if !diagnosticsContain(resp.Diagnostics, "Could not attach new default team to pipeline") {
		t.Fatalf("Update() diagnostics = %v, want the attach to have failed rather than detaching the previous team", resp.Diagnostics)
	}

	var persisted pipelineResourceModel
	if diags := resp.State.Get(t.Context(), &persisted); diags.HasError() {
		t.Fatalf("Reading the persisted state = %v", diags)
	}
	if got := persisted.DefaultTeamId.ValueString(); got != previousTeamID {
		t.Errorf("Persisted default_team_id = %q, want %q: the new team is not attached, so it cannot be recorded", got, previousTeamID)
	}
}

// updateWithDefaultTeamSwap runs Update over a plan that swaps default_team_id from previousTeamID
// to newTeamID, against the stub server at url.
func updateWithDefaultTeamSwap(t *testing.T, url, previousTeamID, newTeamID string) fwresource.UpdateResponse {
	t.Helper()

	p := &pipelineResource{client: newRetryTestClient(t, url, 0, time.Millisecond)}

	ctx := t.Context()
	schema := resourceSchema(ctx, t, p)

	shared := map[string]tftypes.Value{
		"id":         tftypes.NewValue(tftypes.String, "pipeline-id"),
		"name":       tftypes.NewValue(tftypes.String, "p"),
		"repository": tftypes.NewValue(tftypes.String, "git@github.com:org/repo.git"),
		"steps":      tftypes.NewValue(tftypes.String, "steps: []"),
		"archived":   tftypes.NewValue(tftypes.Bool, false),
	}
	prior := map[string]tftypes.Value{
		"slug":            tftypes.NewValue(tftypes.String, "p"),
		"default_team_id": tftypes.NewValue(tftypes.String, previousTeamID),
	}
	planned := map[string]tftypes.Value{"default_team_id": tftypes.NewValue(tftypes.String, newTeamID)}
	maps.Copy(prior, shared)
	maps.Copy(planned, shared)

	priorRaw := nullObjectWith(ctx, t, schema.Type(), prior)
	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
		State:  tfsdk.State{Schema: schema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: schema, Raw: nullObjectWith(ctx, t, schema.Type(), planned)},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: schema, Raw: priorRaw}}

	p.Update(ctx, req, &resp)

	return resp
}

// Exercise Terraform's plan/apply consistency checks, not just the attribute modifier:
// a restricted refresh returns null, while a write-authorized mutation returns the URL.
func TestUnitPipelineWebhookURLUpdates(t *testing.T) {
	for _, hideOnRead := range []bool{true, false} {
		t.Run(fmt.Sprintf("hideOnRead=%t", hideOnRead), func(t *testing.T) {
			const address = "buildkite_pipeline.test"
			const githubRepository = "https://github.com/example/test.git"
			const githubURL = "https://webhook.buildkite.com/deliver/github"
			// Stands in for a repository with no per-pipeline webhook URL, such as Code Storage.
			const noWebhookRepository = "https://git.example.com/example/test.git"
			// Updates keep the URL; a repository without a per-pipeline webhook URL returns null.
			webhookURLs := map[string]any{githubRepository: githubURL, noWebhookRepository: nil}
			var mu sync.Mutex
			var exists bool
			pipeline := map[string]any{
				"__typename": "Pipeline", "id": "pipeline-id", "pipelineUuid": "pipeline-uuid",
				"slug": "test", "badgeURL": "https://badge.buildkite.com/test.svg",
				"visibility": "PRIVATE", "archived": false, "teams": map[string]any{"edges": []any{}},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var request struct {
					OperationName string `json:"operationName"`
					Query         string `json:"query"`
					Variables     struct {
						Input map[string]any `json:"input"`
					} `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var data any
				switch request.OperationName {
				case "createPipeline", "updatePipeline":
					maps.Copy(pipeline, request.Variables.Input)
					exists = true
					repository, _ := request.Variables.Input["repository"].(map[string]any)
					repositoryURL, _ := repository["url"].(string)
					webhookURL, ok := webhookURLs[repositoryURL]
					if !ok {
						t.Errorf("unexpected repository: %q", repositoryURL)
					}
					pipeline["webhookURL"] = webhookURL
					field := "pipelineCreate"
					if request.OperationName == "updatePipeline" {
						field = "pipelineUpdate"
					}
					data = map[string]any{field: map[string]any{"pipeline": pipeline}}
				case "getNode":
					var node any
					if exists {
						read := maps.Clone(pipeline)
						if hideOnRead {
							read["webhookURL"] = nil
						}
						node = read
					}
					data = map[string]any{"node": node}
				case "deletePipeline":
					exists = false
					data = map[string]any{"pipelineDelete": map[string]any{"clientMutationId": nil}}
				default:
					if request.OperationName != "" || !strings.Contains(request.Query, "organization(slug:") {
						t.Errorf("unexpected GraphQL request: %s", request.Query)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					data = map[string]any{"organization": map[string]any{"id": "organization-id"}}
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
					t.Errorf("encode response: %v", err)
				}
			}))
			defer server.Close()

			config := func(repository, description string) string {
				return fmt.Sprintf(`
provider "buildkite" {
  organization = "test-org"
  api_token = "dummy"
  graphql_url = %q
  rest_url = %q
}
resource "buildkite_pipeline" "test" {
  name = "test"
  repository = %q
  description = %q
}
`, server.URL, server.URL, repository, description)
			}
			// A URL the refresh could see is kept from state, so the update plan does not print it as changing.
			// One it could not see is stored as "" and stays unknown, so the URL the apply returns is accepted.
			sameRepositoryCheck := plancheck.ExpectKnownValue(address, tfjsonpath.New("webhook_url"), knownvalue.StringExact(githubURL))
			if hideOnRead {
				sameRepositoryCheck = plancheck.ExpectUnknownValue(address, tfjsonpath.New("webhook_url"))
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: protoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{
						Config: config(githubRepository, "original"),
						Check:  resource.TestCheckResourceAttr(address, "webhook_url", githubURL),
					},
					{Config: config(githubRepository, "original"), PlanOnly: true},
					{
						Config: config(githubRepository, "updated"),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(address, plancheck.ResourceActionUpdate),
								sameRepositoryCheck,
							},
						},
						Check: resource.ComposeAggregateTestCheckFunc(
							resource.TestCheckResourceAttr(address, "description", "updated"),
							resource.TestCheckResourceAttr(address, "webhook_url", githubURL),
						),
					},
					{Config: config(githubRepository, "updated"), PlanOnly: true},
					{
						// A repository change can leave the pipeline without a per-pipeline webhook URL.
						Config: config(noWebhookRepository, "updated"),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(address, plancheck.ResourceActionUpdate),
								plancheck.ExpectUnknownValue(address, tfjsonpath.New("webhook_url")),
							},
						},
						Check: resource.TestCheckResourceAttr(address, "webhook_url", ""),
					},
					{Config: config(noWebhookRepository, "updated"), PlanOnly: true},
					{
						// With "" in state, the URL a move back returns is accepted.
						Config: config(githubRepository, "updated"),
						ConfigPlanChecks: resource.ConfigPlanChecks{
							PreApply: []plancheck.PlanCheck{
								plancheck.ExpectResourceAction(address, plancheck.ResourceActionUpdate),
								plancheck.ExpectUnknownValue(address, tfjsonpath.New("webhook_url")),
							},
						},
						Check: resource.TestCheckResourceAttr(address, "webhook_url", githubURL),
					},
					{Config: config(githubRepository, "updated"), PlanOnly: true},
				},
			})
			mu.Lock()
			defer mu.Unlock()
			if exists {
				t.Error("pipeline still exists after destroy")
			}
		})
	}
}

func TestUnitPipelineOriginProviderSettings(t *testing.T) {
	const address = "buildkite_pipeline.test"
	fields := []struct {
		rest         string
		graphql      string
		defaultValue bool
	}{
		{"skip_pull_request_builds_for_existing_commits", "skipPullRequestBuildsForExistingCommits", true},
		{"build_pull_request_labels_changed", "buildPullRequestLabelsChanged", false},
		{"build_pull_request_ready_for_review", "buildPullRequestReadyForReview", false},
		{"build_pull_request_reopened", "buildPullRequestReopened", false},
		{"build_pull_request_edited", "buildPullRequestEdited", false},
		{"build_pull_request_base_branch_changed", "buildPullRequestBaseBranchChanged", false},
		{"build_pull_request_review_submitted", "buildPullRequestReviewSubmitted", false},
		{"build_branches", "buildBranches", true},
		{"build_pull_requests", "buildPullRequests", true},
		{"build_tags", "buildTags", false},
		{"publish_commit_status", "publishCommitStatus", true},
		{"cancel_deleted_branch_builds", "cancelDeletedBranchBuilds", false},
	}
	settings := map[string]bool{}
	for _, field := range fields {
		settings[field.rest] = field.defaultValue
	}
	var mu sync.Mutex
	var exists bool
	pipeline := map[string]any{
		"__typename": "Pipeline", "id": "pipeline-id", "pipelineUuid": "pipeline-uuid",
		"slug": "test", "badgeURL": "https://badge.buildkite.com/test.svg",
		"visibility": "PRIVATE", "archived": false, "teams": map[string]any{"edges": []any{}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var response any
		if r.Method == http.MethodPatch && r.URL.Path == "/v2/organizations/test-org/pipelines/test" {
			var request struct {
				Settings map[string]any `json:"provider_settings"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode REST settings: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for key, value := range request.Settings {
				if _, supported := settings[key]; supported {
					boolean, ok := value.(bool)
					if !ok {
						t.Errorf("REST setting %s: expected bool, got %v", key, value)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					settings[key] = boolean
				}
			}
			response = map[string]any{"slug": "test", "provider": map[string]any{"settings": settings}}
		} else {
			var request struct {
				OperationName string `json:"operationName"`
				Query         string `json:"query"`
				Variables     struct {
					Input map[string]any `json:"input"`
				} `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode GraphQL request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var data any
			switch request.OperationName {
			case "createPipeline", "updatePipeline":
				maps.Copy(pipeline, request.Variables.Input)
				exists = true
				field := "pipelineCreate"
				if request.OperationName == "updatePipeline" {
					field = "pipelineUpdate"
				}
				data = map[string]any{field: map[string]any{"pipeline": pipeline}}
			case "getNode":
				var node any
				if exists {
					node = pipeline
				}
				data = map[string]any{"node": node}
			case "getPipelineId":
				data = map[string]any{"pipeline": map[string]any{"id": "pipeline-id"}}
			case "getPipelineProviderSettings":
				// A GraphQL response contains only fields selected on the Origin type.
				_, selection, _ := strings.Cut(request.Query, "... on RepositoryProviderCursorOrigin {")
				selection, _, _ = strings.Cut(selection, "}")
				selected := map[string]any{}
				for _, field := range fields {
					if strings.Contains(selection, field.graphql) {
						selected[field.graphql] = settings[field.rest]
					}
				}
				data = map[string]any{"node": map[string]any{
					"__typename": "Pipeline",
					"repository": map[string]any{"provider": map[string]any{
						"__typename": "RepositoryProviderCursorOrigin", "settings": selected,
					}},
				}}
			case "deletePipeline":
				exists = false
				data = map[string]any{"pipelineDelete": map[string]any{"clientMutationId": nil}}
			default:
				if request.OperationName != "" || !strings.Contains(request.Query, "organization(slug:") {
					t.Errorf("unexpected GraphQL request: %s", request.Query)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				data = map[string]any{"organization": map[string]any{"id": "organization-id"}}
			}
			response = map[string]any{"data": data}
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}))
	defer server.Close()

	var steps []resource.TestStep
	for _, mode := range []string{"defaults", "mixed", "inverted"} {
		var configSettings strings.Builder
		if mode == "defaults" {
			configSettings.WriteString("build_branches = true\nbuild_pull_requests = true\nbuild_tags = false\npublish_commit_status = true\n")
		}
		var checks []resource.TestCheckFunc
		for i, field := range fields {
			value := field.defaultValue
			if mode != "defaults" {
				value = (i%2 == 0) == (mode == "mixed")
				fmt.Fprintf(&configSettings, "%s = %t\n", field.rest, value)
			}
			checks = append(checks, resource.TestCheckResourceAttr(address, "provider_settings."+field.rest, fmt.Sprint(value)))
		}
		config := fmt.Sprintf(`
provider "buildkite" {
  organization = "test-org"
  api_token = "dummy"
  graphql_url = %q
  rest_url = %q
}
resource "buildkite_pipeline" "test" {
  name = "test"
  repository = "https://origin.example/test.git"
  provider_settings = {
    %s
  }
}
`, server.URL, server.URL, configSettings.String())
		steps = append(steps,
			resource.TestStep{Config: config, Check: resource.ComposeAggregateTestCheckFunc(checks...)},
			resource.TestStep{RefreshState: true, Check: resource.ComposeAggregateTestCheckFunc(checks...)},
			resource.TestStep{ResourceName: address, ImportState: true, ImportStateVerify: true},
			resource.TestStep{Config: config, PlanOnly: true},
		)
		if mode != "defaults" {
			driftedValue := mode == "mixed"
			steps = append(steps,
				resource.TestStep{
					PreConfig: func() {
						mu.Lock()
						defer mu.Unlock()
						settings["cancel_deleted_branch_builds"] = driftedValue
					},
					RefreshState:       true,
					ExpectNonEmptyPlan: true,
					Check: resource.TestCheckResourceAttr(address,
						"provider_settings.cancel_deleted_branch_builds", fmt.Sprint(driftedValue)),
				},
				resource.TestStep{
					Config: config,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PreApply: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction(address, plancheck.ResourceActionUpdate),
						},
					},
					Check: resource.ComposeAggregateTestCheckFunc(checks...),
				},
				resource.TestStep{Config: config, PlanOnly: true},
			)
		}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		Steps:                    steps,
	})
	mu.Lock()
	defer mu.Unlock()
	if exists {
		t.Error("pipeline still exists after destroy")
	}
}
