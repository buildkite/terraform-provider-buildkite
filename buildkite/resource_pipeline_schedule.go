package buildkite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resource_schema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

type pipelineSchedule struct {
	client *Client
}

type pipelineScheduleResourceModel struct {
	Id         types.String `tfsdk:"id"`
	Uuid       types.String `tfsdk:"uuid"`
	Label      types.String `tfsdk:"label"`
	Cronline   types.String `tfsdk:"cronline"`
	Commit     types.String `tfsdk:"commit"`
	Branch     types.String `tfsdk:"branch"`
	Message    types.String `tfsdk:"message"`
	Env        types.Map    `tfsdk:"env"`
	Enabled    types.Bool   `tfsdk:"enabled"`
	PipelineId types.String `tfsdk:"pipeline_id"`
}

func newPipelineScheduleResource() resource.Resource {
	return &pipelineSchedule{}
}

func (ps *pipelineSchedule) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pipeline_schedule"
}

func (ps *pipelineSchedule) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	ps.client = req.ProviderData.(*Client)
}

func (ps *pipelineSchedule) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = resource_schema.Schema{
		MarkdownDescription: heredoc.Doc(`
			A pipeline schedule is a schedule that triggers a pipeline to run at a specific time.

			You can find more information in the [documentation](https://buildkite.com/docs/pipelines/scheduled-builds).
		`),
		Attributes: map[string]resource_schema.Attribute{
			"id": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The GraphQL ID of the schedule.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the schedule.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"pipeline_id": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The GraphQL ID of the pipeline that this schedule belongs to.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"label": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "A label to describe the schedule.",
			},
			"cronline": resource_schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The cronline that describes when the schedule should run. See" +
					"[here](https://buildkite.com/docs/pipelines/scheduled-builds#schedule-intervals) for supported syntax.",
			},
			"branch": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The branch that the schedule should run on.",
			},
			"commit": resource_schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The commit that the schedule should run on.",
				Default:             stringdefault.StaticString("HEAD"),
			},
			"message": resource_schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The message the builds show for builds created by this schedule.",
			},
			"env": resource_schema.MapAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "The environment variables that scheduled builds should use. An empty map (`{}`) is equivalent to omitting this attribute at the API level. If Buildkite hides these values, Terraform keeps the previous state and cannot detect changes made outside Terraform or read existing values during import.",
			},
			"enabled": resource_schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Whether the schedule is enabled or not.",
				Default:             booldefault.StaticBool(true),
			},
		},
	}
}

func (ps *pipelineSchedule) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, state pipelineScheduleResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := ps.client.createTimeout(ctx)

	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	envVars := envVarsMapFromTfToString(ctx, plan.Env)
	var apiResponse *createPipelineScheduleResponse

	err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		var err error

		apiResponse, err = createPipelineSchedule(ctx,
			ps.client.genqlient,
			plan.PipelineId.ValueString(),
			plan.Label.ValueStringPointer(),
			plan.Cronline.ValueStringPointer(),
			plan.Message.ValueStringPointer(),
			plan.Commit.ValueStringPointer(),
			plan.Branch.ValueStringPointer(),
			&envVars,
			plan.Enabled.ValueBool())

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to create Pipeline schedule",
			fmt.Sprintf("Unable to create Pipeline schedule: %s", err.Error()),
		)
		return
	}

	state.PipelineId = types.StringValue(apiResponse.PipelineScheduleCreate.Pipeline.Id)
	state.Id = types.StringValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Id)
	state.Uuid = types.StringValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Uuid)
	state.Label = types.StringPointerValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Label)
	state.Branch = types.StringPointerValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Branch)
	state.Commit = types.StringPointerValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Commit)
	state.Cronline = types.StringPointerValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Cronline)
	state.Message = types.StringPointerValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Message)
	state.Enabled = types.BoolValue(apiResponse.PipelineScheduleCreate.PipelineScheduleEdge.Node.Enabled)
	state.Env = plan.Env

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (ps *pipelineSchedule) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state pipelineScheduleResourceModel

	diagsState := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diagsState...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := ps.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()

	var apiResponse *getPipelineScheduleResponse
	includeEnv := true
	err := retry.RetryContext(requestCtx, timeouts, func() *retry.RetryError {
		var err error
		apiResponse, err = getPipelineSchedule(requestCtx, ps.client.genqlient, state.Id.ValueString(), includeEnv)
		// Workload identities receive a scope error instead of a null env.
		var errs gqlerror.List
		if includeEnv && errors.As(err, &errs) && len(errs) == 1 &&
			errs[0].Extensions["code"] == "INSUFFICIENT_SCOPE" && errs[0].Extensions["field"] == "PipelineSchedule.env" {
			includeEnv = false
			apiResponse, err = getPipelineSchedule(requestCtx, ps.client.genqlient, state.Id.ValueString(), includeEnv)
		}

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to read Pipeline schedule",
			fmt.Sprintf("Unable to read Pipeline schedule: %s", err.Error()),
		)
		return
	}

	if pipelineScheduleNode, ok := apiResponse.GetNode().(*getPipelineScheduleNodePipelineSchedule); ok {
		if pipelineScheduleNode == nil {
			resp.Diagnostics.AddError(
				"Unable to read Pipeline schedule",
				"Error getting Pipeline schedule: nil response",
			)
			return
		}
		if pipelineScheduleNode.Env == nil {
			resp.Diagnostics.AddWarning("Cannot read pipeline schedule environment variables",
				"Buildkite hid the environment variables for schedule "+state.Id.ValueString()+". Terraform kept the previous state and cannot detect changes made outside Terraform.")
		}
		updatePipelineScheduleNode(requestCtx, &state, *pipelineScheduleNode)
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	} else {
		resp.Diagnostics.AddWarning(
			"Pipeline schedule not found",
			"Removing Pipeline schedule from state...",
		)
		resp.State.RemoveResource(ctx)
	}
}

func (ps *pipelineSchedule) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var state, plan pipelineScheduleResourceModel

	diagsState := req.State.Get(ctx, &state)
	diagsPlan := req.Plan.Get(ctx, &plan)

	resp.Diagnostics.Append(diagsState...)
	resp.Diagnostics.Append(diagsPlan...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := ps.client.updateTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	input := PipelineScheduleUpdateInput{
		Id:       state.Id.ValueString(),
		Label:    plan.Label.ValueStringPointer(),
		Cronline: plan.Cronline.ValueStringPointer(),
		Branch:   plan.Branch.ValueStringPointer(),
		Commit:   plan.Commit.ValueStringPointer(),
		Message:  plan.Message.ValueStringPointer(),
		Enabled:  plan.Enabled.ValueBoolPointer(),
	}
	// Switching between null and {} must not clear hidden variables.
	bothEmpty := len(plan.Env.Elements()) == 0 && len(state.Env.Elements()) == 0
	if !bothEmpty && !plan.Env.Equal(state.Env) {
		envVars := envVarsMapFromTfToString(ctx, plan.Env)
		input.Env = &envVars
	}

	err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		var err error
		_, err = updatePipelineSchedule(ctx,
			ps.client.genqlient,
			input,
		)

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to update Pipeline schedule",
			fmt.Sprintf("Unable to update Pipeline schedule: %s", err.Error()),
		)
		return
	}

	plan.Id = state.Id
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (ps *pipelineSchedule) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var plan pipelineScheduleResourceModel

	diagsPlan := req.State.Get(ctx, &plan)
	resp.Diagnostics.Append(diagsPlan...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := ps.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		_, err := deletePipelineSchedule(ctx, ps.client.genqlient, plan.Id.ValueString())

		if err != nil && isPipelineScheduleNotFoundError(err) {
			return nil
		}

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to delete Pipeline schedule",
			fmt.Sprintf("Unable to delete Pipeline schedule: %s", err.Error()),
		)
		return
	}
}

func (ps *pipelineSchedule) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// <pipeline slug>/<schedule uuid> is also accepted and resolved to the GraphQL ID
	if pipeline, uuid, ok := parsePipelineScheduleImportID(req.ID); ok {
		r, err := getPipelineScheduleBySlug(ctx, ps.client.genqlient, fmt.Sprintf("%s/%s/%s", ps.client.organization, pipeline, uuid))
		if err == nil && r.PipelineSchedule.Id == "" {
			err = fmt.Errorf("no pipeline schedule with that slug and UUID")
		}
		if err != nil {
			resp.Diagnostics.AddError("Unable to import pipeline schedule", fmt.Sprintf("Could not find pipeline schedule %q: %s", req.ID, err.Error()))
			return
		}
		req.ID = r.PipelineSchedule.Id
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func envVarsArrayToMap(ctx context.Context, envVars []*string) types.Map {
	envVarsMap := make(map[string]string)
	for _, envVar := range envVars {
		if envVar != nil {
			key, value, _ := strings.Cut(*envVar, "=")
			envVarsMap[key] = value
		}
	}
	if len(envVarsMap) == 0 {
		return types.MapNull(types.StringType)
	}

	m, _ := types.MapValueFrom(ctx, types.StringType, envVarsMap)
	return m
}

func envVarsMapFromTfToString(ctx context.Context, m types.Map) string {
	b := new(bytes.Buffer)

	for key, value := range m.Elements() {
		fmt.Fprintf(b, "%s=%s\n", key, value)
	}
	return b.String()
}

func updatePipelineScheduleNode(ctx context.Context, psState *pipelineScheduleResourceModel, psNode getPipelineScheduleNodePipelineSchedule) {
	psState.Uuid = types.StringValue(psNode.Uuid)
	psState.Label = types.StringPointerValue(psNode.Label)
	psState.Branch = types.StringPointerValue(psNode.Branch)
	psState.Commit = types.StringPointerValue(psNode.Commit)
	psState.Cronline = types.StringPointerValue(psNode.Cronline)
	psState.Message = types.StringPointerValue(psNode.Message)
	psState.Enabled = types.BoolValue(psNode.Enabled)
	psState.PipelineId = types.StringValue(psNode.Pipeline.Id)
	// A null or omitted env is hidden. An empty list is a visible deletion.
	if psNode.Env == nil {
		return
	}
	newEnv := envVarsArrayToMap(ctx, psNode.Env)
	// API returns empty for both `env = {}` and omitted env; preserve the
	// prior state's shape when there are no env vars to avoid drift.
	priorIsEmptyMap := !psState.Env.IsNull() && len(psState.Env.Elements()) == 0
	preserveEmptyMap := newEnv.IsNull() && priorIsEmptyMap
	if !preserveEmptyMap {
		psState.Env = newEnv
	}
}
