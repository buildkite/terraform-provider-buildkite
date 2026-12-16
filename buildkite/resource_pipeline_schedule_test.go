package buildkite

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	genqlient "github.com/Khan/genqlient/graphql"
	frameworkresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

type fakeGraphQLClient struct {
	handler func(ctx context.Context, req *genqlient.Request, resp *genqlient.Response) error
}

func (f *fakeGraphQLClient) MakeRequest(ctx context.Context, req *genqlient.Request, resp *genqlient.Response) error {
	return f.handler(ctx, req, resp)
}

// TestPipelineScheduleDeleteSurfacesParentPipelineNotFound pins the fix for the customer bug:
// pipelineScheduleDelete returning "No pipeline found" (which it does when the schedule's parent
// pipeline is invisible to the viewer — archived, missing RBAC, token in the wrong org) must
// NOT be reported as a successful destroy. The schedule may still exist upstream.
func TestPipelineScheduleDeleteSurfacesParentPipelineNotFound(t *testing.T) {
	var calls int
	fake := &fakeGraphQLClient{
		handler: func(ctx context.Context, req *genqlient.Request, resp *genqlient.Response) error {
			calls++
			return gqlerror.List{&gqlerror.Error{Message: "No pipeline found"}}
		},
	}
	r := &pipelineSchedule{client: &Client{genqlient: fake}}

	var schemaResp frameworkresource.SchemaResponse
	r.Schema(context.Background(), frameworkresource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", schemaResp.Diagnostics)
	}

	state := tfsdk.State{Schema: schemaResp.Schema}
	model := pipelineScheduleResourceModel{
		Id:         types.StringValue("UGlwZWxpbmVTY2hlZHVsZS0tLWJhMjNiZWZiLTU1NTctNDI1NC1hZTU1LTc4OGM0Y2I5MjBiOQ=="),
		Uuid:       types.StringValue("ba23befb-5557-4254-ae55-788c4cb920b9"),
		PipelineId: types.StringValue("UGlwZWxpbmUtLS0wMTlmNWRlOC1iNDJhLTQxNDgtYTA5OS03ZWVmM2JjNjNjOTg="),
		Label:      types.StringValue("Nightly build"),
		Cronline:   types.StringValue("@midnight"),
		Branch:     types.StringValue("main"),
		Commit:     types.StringNull(),
		Message:    types.StringNull(),
		Env:        types.MapNull(types.StringType),
		Enabled:    types.BoolValue(true),
	}
	if diags := state.Set(context.Background(), &model); diags.HasError() {
		t.Fatalf("state.Set: %v", diags)
	}

	resp := frameworkresource.DeleteResponse{State: state}
	r.Delete(context.Background(), frameworkresource.DeleteRequest{State: state}, &resp)

	if calls == 0 {
		t.Fatal("Delete did not call the GraphQL client")
	}
	if !resp.Diagnostics.HasError() {
		t.Fatal(`Delete silently swallowed a "No pipeline found" response from pipelineScheduleDelete; the schedule may still exist upstream`)
	}
}

func TestAccNonAdminPipelineSchedule(t *testing.T) {
	pipelineName := testAccResourceName() + "-nonadmin-schedule"
	config := func(label, cronline string) string {
		return testAccPipelineConfigWithTeam(pipelineName, "Non-admin schedule lifecycle") + fmt.Sprintf(`
			resource "buildkite_pipeline_schedule" "schedule" {
				pipeline_id = buildkite_pipeline.pipeline.id
				branch = "main"
				label = %q
				cronline = %q
				enabled = false
			}
		`, label, cronline)
	}
	check := func(label, cronline string) resource.TestCheckFunc {
		return resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr("buildkite_pipeline_schedule.schedule", "label", label),
			resource.TestCheckResourceAttr("buildkite_pipeline_schedule.schedule", "cronline", cronline),
			resource.TestCheckResourceAttr("buildkite_pipeline_schedule.schedule", "enabled", "false"),
			resource.TestCheckResourceAttrPair("buildkite_pipeline_schedule.schedule", "pipeline_id", "buildkite_pipeline.pipeline", "id"),
			func(s *terraform.State) error {
				schedule := s.RootModule().Resources["buildkite_pipeline_schedule.schedule"]
				remote, err := getPipelineSchedule(context.Background(), genqlientGraphql, schedule.Primary.ID, true)
				if err != nil {
					return err
				}
				node, ok := remote.Node.(*getPipelineScheduleNodePipelineSchedule)
				if !ok || node == nil {
					return fmt.Errorf("remote pipeline schedule not found")
				}
				pipelineID := s.RootModule().Resources["buildkite_pipeline.pipeline"].Primary.ID
				if node.Pipeline.Id != pipelineID || node.Label == nil || *node.Label != label || node.Cronline == nil || *node.Cronline != cronline || node.Enabled {
					return fmt.Errorf("remote schedule does not match the expected pipeline, label, cronline, and disabled state")
				}
				return nil
			},
		)
	}

	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccNonAdminPreCheck(t) },
		ProtoV6ProviderFactories: protoV6ProviderFactories(),
		CheckDestroy: func(s *terraform.State) error {
			if err := testAccCheckPipelineScheduleDestroy(s); err != nil {
				return err
			}
			return testAccCheckPipelineDestroy(s)
		},
		Steps: []resource.TestStep{
			{
				Config: config("Created schedule", "0 3 * * *"),
				Check:  check("Created schedule", "0 3 * * *"),
			},
			{
				Config: config("Updated schedule", "15 5 * * 1"),
				Check:  check("Updated schedule", "15 5 * * 1"),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("buildkite_pipeline_schedule.schedule", plancheck.ResourceActionUpdate),
					},
					PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				ResourceName:      "buildkite_pipeline_schedule.schedule",
				ImportState:       true,
				ImportStateIdFunc: testAccImportIDFromAttributes("buildkite_pipeline.pipeline", "slug", "buildkite_pipeline_schedule.schedule", "uuid"),
				ImportStateVerify: true,
			},
		},
	})
}

func TestAccBuildkitePipelineSchedule(t *testing.T) {
	t.Parallel()
	config := func(name, cronline, label, env string, enabled bool) string {
		return fmt.Sprintf(`
			provider "buildkite" {
				timeouts = {
					create = "60s"
					read = "60s"
					update = "60s"
					delete = "60s"
				}
			}

			resource "buildkite_pipeline" "pipeline" {
				name = "%s"
				repository = "https://github.com/buildkite/terraform-provider-buildkite.git"
			}

			resource "buildkite_pipeline_schedule" "pipeline" {
				pipeline_id = buildkite_pipeline.pipeline.id
				branch = "main"
				cronline = "%s"
				label = "%s"
				env = {
					%s
				}
				enabled = %v
			}
		`, name, cronline, label, env, enabled)
	}

	loadPipeline := func(name string, pipeline *getPipelinePipeline) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			slug := fmt.Sprintf("%s/%s", getenv("BUILDKITE_ORGANIZATION_SLUG"), name)
			resp, err := getPipeline(context.Background(), genqlientGraphql, slug)
			*pipeline = resp.Pipeline
			return err
		}
	}
	loadPipelineSchedule := func(schedule *PipelineScheduleValues) resource.TestCheckFunc {
		return func(s *terraform.State) error {
			scheduleRes := s.RootModule().Resources["buildkite_pipeline_schedule.pipeline"]
			resp, err := getPipelineSchedule(context.Background(), genqlientGraphql, scheduleRes.Primary.ID, true)
			if err != nil {
				return err
			}
			if node, ok := resp.Node.(*getPipelineScheduleNodePipelineSchedule); ok {
				*schedule = node.PipelineScheduleValues
				return nil
			}
			return fmt.Errorf("pipeline schedule node is invalid")
		}
	}

	t.Run("pipeline schedule can be created", func(t *testing.T) {
		var pipeline getPipelinePipeline
		var schedule PipelineScheduleValues
		pipelineName := testAccResourceName()
		label := testAccResourceName()
		cronline := "0 * * * *"

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineScheduleDestroy,
			Steps: []resource.TestStep{
				{
					Config: config(pipelineName, cronline, label, "FOO = \"BAR=2f\"", true),
					Check: resource.ComposeAggregateTestCheckFunc(
						// Schedules need a pipeline
						loadPipeline(pipelineName, &pipeline),
						// Confirm the schedule exists in the buildkite API
						loadPipelineSchedule(&schedule),
						// Confirm the schedule has the correct values in Buildkite's system
						func(s *terraform.State) error {
							if pipeline.Id != schedule.Pipeline.Id {
								return fmt.Errorf("remote pipeline schedule pipeline ID (%s) doesn't match expected value (%s)", schedule.Pipeline.Id, pipeline.Id)
							}
							l := *schedule.Label
							if l != label {
								return fmt.Errorf("remote pipeline schedule label (%s) doesn't match expected value (%s)", l, label)
							}
							if *schedule.Cronline != cronline {
								return fmt.Errorf("remote pipeline schedule cronline (%s) doesn't match expected value (%s)", *schedule.Cronline, cronline)
							}
							return nil
						},
						// Confirm the pipeline has the correct values in terraform state
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "label", label),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "cronline", cronline),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "branch", "main"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "env.FOO", "BAR=2f"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "enabled", "true"),
					),
				},
				{
					ResourceName:      "buildkite_pipeline_schedule.pipeline",
					ImportState:       true,
					ImportStateId:     schedule.Id,
					ImportStateVerify: true,
				},
				{
					// <pipeline slug>/<schedule uuid> is also accepted
					ResourceName:      "buildkite_pipeline_schedule.pipeline",
					ImportState:       true,
					ImportStateIdFunc: testAccImportIDFromAttributes("buildkite_pipeline.pipeline", "slug", "buildkite_pipeline_schedule.pipeline", "uuid"),
					ImportStateVerify: true,
				},
			},
		})
	})

	t.Run("pipeline schedule can be updated", func(t *testing.T) {
		var pipeline getPipelinePipeline
		var schedule PipelineScheduleValues
		pipelineName := testAccResourceName()
		label := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineScheduleDestroy,
			Steps: []resource.TestStep{
				{
					Config: config(pipelineName, "0 * * * *", label, "FOO = \"bar\"", true),
					Check: resource.ComposeAggregateTestCheckFunc(
						// Schedules need a pipeline
						loadPipeline(pipelineName, &pipeline),
						// Confirm the schedule exists in the buildkite API
						loadPipelineSchedule(&schedule),
						// Confirm the schedule has the correct values in Buildkite's system
						func(s *terraform.State) error {
							if pipeline.Id != schedule.Pipeline.Id {
								return fmt.Errorf("remote pipeline schedule pipeline ID (%s) doesn't match expected value (%s)", schedule.Pipeline.Id, pipeline.Id)
							}
							if *schedule.Label != label {
								return fmt.Errorf("remote pipeline schedule label (%s) doesn't match expected value (%s)", *schedule.Label, label)
							}
							if *schedule.Cronline != "0 * * * *" {
								return fmt.Errorf("remote pipeline schedule cronline (%s) doesn't match expected value (%s)", *schedule.Cronline, "0 * * * *")
							}
							return nil
						},
						// Confirm the pipeline has the correct values in terraform state
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "label", label),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "cronline", "0 * * * *"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "branch", "main"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "env.FOO", "bar"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "enabled", "true"),
					),
				},
				{
					Config: config(pipelineName, "0 1 * * *", label, "FOO = \"bar\"", false),
					Check: resource.ComposeAggregateTestCheckFunc(
						// Confirm the schedule exists in the buildkite API
						loadPipelineSchedule(&schedule),
						// Confirm the schedule has the correct values in Buildkite's system
						func(s *terraform.State) error {
							if pipeline.Id != schedule.Pipeline.Id {
								return fmt.Errorf("remote pipeline schedule pipeline ID (%s) doesn't match expected value (%s)", schedule.Pipeline.Id, pipeline.Id)
							}
							if *schedule.Label != label {
								return fmt.Errorf("remote pipeline schedule label (%s) doesn't match expected value (%s)", *schedule.Label, label)
							}
							if *schedule.Cronline != "0 1 * * *" {
								return fmt.Errorf("remote pipeline schedule cronline (%s) doesn't match expected value (%s)", *schedule.Cronline, "0 1 * * *")
							}
							return nil
						},
						// Confirm the pipeline has the correct values in terraform state
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "label", label),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "cronline", "0 1 * * *"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "branch", "main"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "env.FOO", "bar"),
						resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "enabled", "false"),
					),
				},
			},
		})
	})

	t.Run("pipeline schedule env transitions between empty and populated", func(t *testing.T) {
		pipelineName := testAccResourceName()
		label := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineScheduleDestroy,
			Steps: []resource.TestStep{
				{
					Config: config(pipelineName, "0 * * * *", label, "", true),
					Check:  resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "env.%", "0"),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
					},
				},
				{
					Config: config(pipelineName, "0 * * * *", label, "FOO = \"bar\"", true),
					Check:  resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "env.FOO", "bar"),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
					},
				},
				{
					Config: config(pipelineName, "0 * * * *", label, "", true),
					Check:  resource.TestCheckResourceAttr("buildkite_pipeline_schedule.pipeline", "env.%", "0"),
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
					},
				},
			},
		})
	})

	t.Run("pipeline schedule is recreated if removed", func(t *testing.T) {
		pipelineName := testAccResourceName()
		label := testAccResourceName()

		resource.ParallelTest(t, resource.TestCase{
			PreCheck:                 func() { testAccPreCheck(t) },
			ProtoV6ProviderFactories: protoV6ProviderFactories(),
			CheckDestroy:             testAccCheckPipelineScheduleDestroy,
			Steps: []resource.TestStep{
				{
					Config: config(pipelineName, "0 * * * *", label, "", true),
					Check: func(s *terraform.State) error {
						ps := s.RootModule().Resources["buildkite_pipeline_schedule.pipeline"]
						_, err := deletePipelineSchedule(context.Background(),
							genqlientGraphql,
							ps.Primary.ID)
						return err
					},
					ExpectNonEmptyPlan: true,
					ConfigPlanChecks: resource.ConfigPlanChecks{
						PostApplyPostRefresh: []plancheck.PlanCheck{
							plancheck.ExpectResourceAction("buildkite_pipeline_schedule.pipeline", plancheck.ResourceActionCreate),
						},
					},
				},
			},
		})
	})
}

func TestPipelineScheduleReadHiddenEnv(t *testing.T) {
	ctx := t.Context()
	for _, field := range []string{"", "PipelineSchedule.env", "PipelineSchedule.branch"} {
		t.Run("denied="+field, func(t *testing.T) {
			fake := &fakeGraphQLClient{handler: func(_ context.Context, req *genqlient.Request, resp *genqlient.Response) error {
				if field != "" && req.Variables.(*__getPipelineScheduleInput).IncludeEnv {
					return gqlerror.List{&gqlerror.Error{Message: "scope denied", Extensions: map[string]any{"code": "INSUFFICIENT_SCOPE", "field": field}}}
				}
				return json.Unmarshal([]byte(`{"node":{"__typename":"PipelineSchedule","id":"schedule","branch":"next","env":null,"pipeline":{"id":"pipeline"}}}`), resp.Data)
			}}
			r := &pipelineSchedule{client: &Client{genqlient: fake}}
			var schema frameworkresource.SchemaResponse
			r.Schema(ctx, frameworkresource.SchemaRequest{}, &schema)
			state := tfsdk.State{Schema: schema.Schema}
			env, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{"FOO": "bar"})
			if d := state.Set(ctx, pipelineScheduleResourceModel{Id: types.StringValue("schedule"), Env: env}); d.HasError() {
				t.Fatal(d)
			}
			resp := frameworkresource.ReadResponse{State: state}
			r.Read(ctx, frameworkresource.ReadRequest{State: state}, &resp)
			if field == "PipelineSchedule.branch" {
				if !resp.Diagnostics.HasError() {
					t.Fatal("expected unrelated scope error")
				}
				return
			}
			if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 {
				t.Fatalf("expected a warning: %v", resp.Diagnostics)
			}
			var got pipelineScheduleResourceModel
			if d := resp.State.Get(ctx, &got); d.HasError() {
				t.Fatal(d)
			}
			if !got.Env.Equal(env) || got.Branch.ValueString() != "next" {
				t.Fatalf("unexpected refresh: %+v", got)
			}
		})
	}
}

func TestPipelineScheduleReadHiddenEnvAfterFailedUpdate(t *testing.T) {
	ctx := t.Context()
	fake := &fakeGraphQLClient{handler: func(_ context.Context, req *genqlient.Request, resp *genqlient.Response) error {
		if req.OpName == "updatePipelineSchedule" {
			return gqlerror.List{&gqlerror.Error{Message: "Permission denied"}}
		}
		return json.Unmarshal([]byte(`{"node":{"__typename":"PipelineSchedule","id":"schedule","env":null,"pipeline":{"id":"pipeline"}}}`), resp.Data)
	}}
	r := &pipelineSchedule{client: &Client{genqlient: fake}}
	var schema frameworkresource.SchemaResponse
	r.Schema(ctx, frameworkresource.SchemaRequest{}, &schema)
	state := tfsdk.State{Schema: schema.Schema}
	plan := tfsdk.Plan{Schema: schema.Schema}
	oldEnv, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{"FOO": "old"})
	newEnv, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{"FOO": "new"})
	model := pipelineScheduleResourceModel{Id: types.StringValue("schedule"), Env: oldEnv}
	if d := state.Set(ctx, model); d.HasError() {
		t.Fatal(d)
	}
	model.Env = newEnv
	if d := plan.Set(ctx, model); d.HasError() {
		t.Fatal(d)
	}

	update := frameworkresource.UpdateResponse{State: state}
	r.Update(ctx, frameworkresource.UpdateRequest{State: state, Plan: plan}, &update)
	if !update.Diagnostics.HasError() {
		t.Fatal("expected the schedule update to fail")
	}

	read := frameworkresource.ReadResponse{State: update.State}
	r.Read(ctx, frameworkresource.ReadRequest{State: update.State}, &read)
	if read.Diagnostics.HasError() {
		t.Fatal(read.Diagnostics)
	}
	if d := read.State.Get(ctx, &model); d.HasError() {
		t.Fatal(d)
	}
	if !model.Env.Equal(oldEnv) {
		t.Fatalf("expected the last applied environment %s, got %s", oldEnv, model.Env)
	}
}

func TestPipelineScheduleUpdateEnv(t *testing.T) {
	ctx := t.Context()
	env, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{"FOO": "bar"})
	changed, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{"FOO": "new"})
	empty, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{})
	for _, tc := range []struct {
		name    string
		prior   types.Map
		planned types.Map
		want    string
	}{
		{"unchanged", env, env, ""},
		{"empty after import", types.MapNull(types.StringType), empty, ""},
		{"changed", env, changed, `"FOO=\"new\"\n"`},
		{"removed", env, types.MapNull(types.StringType), `""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var vars struct{ Input map[string]json.RawMessage }
			fake := &fakeGraphQLClient{handler: func(_ context.Context, req *genqlient.Request, _ *genqlient.Response) error {
				data, err := json.Marshal(req.Variables)
				if err != nil {
					return err
				}
				return json.Unmarshal(data, &vars)
			}}
			r := &pipelineSchedule{client: &Client{genqlient: fake}}
			var schema frameworkresource.SchemaResponse
			r.Schema(ctx, frameworkresource.SchemaRequest{}, &schema)
			state := tfsdk.State{Schema: schema.Schema}
			plan := tfsdk.Plan{Schema: schema.Schema}
			model := pipelineScheduleResourceModel{Id: types.StringValue("schedule"), Branch: types.StringValue("main"), Env: tc.prior}
			if d := state.Set(ctx, model); d.HasError() {
				t.Fatal(d)
			}
			model.Branch, model.Env = types.StringValue("next"), tc.planned
			if d := plan.Set(ctx, model); d.HasError() {
				t.Fatal(d)
			}
			resp := frameworkresource.UpdateResponse{State: state}
			r.Update(ctx, frameworkresource.UpdateRequest{State: state, Plan: plan}, &resp)
			if resp.Diagnostics.HasError() {
				t.Fatal(resp.Diagnostics)
			}
			if string(vars.Input["branch"]) != `"next"` || string(vars.Input["env"]) != tc.want {
				t.Fatalf("unexpected input: %s", vars.Input)
			}
		})
	}
}

func TestUpdatePipelineScheduleNodeEnvDiscriminator(t *testing.T) {
	ctx := context.Background()
	label, cronline, branch, commit, message := "lbl", "0 * * * *", "main", "HEAD", ""
	emptyMap, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{})
	populatedMap, _ := types.MapValueFrom(ctx, types.StringType, map[string]string{"FOO": "bar"})
	fooEqualsBar := "FOO=bar"

	tests := []struct {
		name     string
		priorEnv types.Map
		apiEnv   []*string
		want     func(t *testing.T, got types.Map)
	}{
		{
			name:     "empty map preserved when API returns no env vars",
			priorEnv: emptyMap,
			apiEnv:   []*string{},
			want: func(t *testing.T, got types.Map) {
				if got.IsNull() || len(got.Elements()) != 0 {
					t.Errorf("expected non-null empty map, got %v", got)
				}
			},
		},
		{
			name:     "null preserved when API returns no env vars",
			priorEnv: types.MapNull(types.StringType),
			apiEnv:   []*string{},
			want: func(t *testing.T, got types.Map) {
				if !got.IsNull() {
					t.Errorf("expected null, got %v", got)
				}
			},
		},
		{
			name:     "populated state overwritten with null on out-of-band env deletion",
			priorEnv: populatedMap,
			apiEnv:   []*string{},
			want: func(t *testing.T, got types.Map) {
				if !got.IsNull() {
					t.Errorf("expected null to surface drift, got %v", got)
				}
			},
		},
		{
			name:     "API env vars overwrite null state",
			priorEnv: types.MapNull(types.StringType),
			apiEnv:   []*string{&fooEqualsBar},
			want: func(t *testing.T, got types.Map) {
				if _, ok := got.Elements()["FOO"]; !ok {
					t.Errorf("expected FOO in env, got %v", got)
				}
			},
		},
		{
			name:     "API env vars overwrite empty map state",
			priorEnv: emptyMap,
			apiEnv:   []*string{&fooEqualsBar},
			want: func(t *testing.T, got types.Map) {
				if _, ok := got.Elements()["FOO"]; !ok {
					t.Errorf("expected FOO in env, got %v", got)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := &pipelineScheduleResourceModel{Env: tt.priorEnv}
			node := getPipelineScheduleNodePipelineSchedule{
				Env: tt.apiEnv,
				PipelineScheduleValues: PipelineScheduleValues{
					Id:       "schedule-id",
					Uuid:     "schedule-uuid",
					Label:    &label,
					Cronline: &cronline,
					Message:  &message,
					Commit:   &commit,
					Branch:   &branch,
					Enabled:  true,
					Pipeline: PipelineScheduleValuesPipeline{Id: "pipeline-id"},
				},
			}
			updatePipelineScheduleNode(ctx, state, node)
			tt.want(t, state.Env)
		})
	}
}

// Testcase destroyer function
func testAccCheckPipelineScheduleDestroy(s *terraform.State) error {
	for _, rs := range s.RootModule().Resources {
		if rs.Type != "buildkite_pipeline_schedule" {
			continue
		}

		resp, err := getPipelineSchedule(context.Background(), genqlientGraphql, rs.Primary.ID, true)
		if err != nil {
			if isResourceNotFoundError(err) {
				continue
			}
			return err
		}

		if node, ok := resp.GetNode().(*getPipelineScheduleNodePipelineSchedule); ok && node != nil {
			return fmt.Errorf("pipeline schedule still exists upstream: %s", node.Id)
		}
	}
	return nil
}
