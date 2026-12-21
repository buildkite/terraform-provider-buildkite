package buildkite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resource_schema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
)

type organizationRuleResourceModel struct {
	ID          types.String `tfsdk:"id"`
	UUID        types.String `tfsdk:"uuid"`
	Description types.String `tfsdk:"description"`
	Type        types.String `tfsdk:"type"`
	Value       types.String `tfsdk:"value"`
	SourceType  types.String `tfsdk:"source_type"`
	SourceUUID  types.String `tfsdk:"source_uuid"`
	TargetType  types.String `tfsdk:"target_type"`
	TargetUUID  types.String `tfsdk:"target_uuid"`
	Effect      types.String `tfsdk:"effect"`
	Action      types.String `tfsdk:"action"`
}

type ruleDocument struct {
	Rule  string          `json:"rule"`
	Value json.RawMessage `json:"value"`
}

type organizationRuleResource struct {
	client *Client
}

func newOrganizationRuleResource() resource.Resource {
	return &organizationRuleResource{}
}

func (organizationRuleResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization_rule"
}

func (or *organizationRuleResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	or.client = req.ProviderData.(*Client)
}

func (organizationRuleResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = resource_schema.Schema{
		MarkdownDescription: heredoc.Doc(`
		An Organization Rule allows specifying explicit rules between two Buildkite resources and the desired effect/action.

		More information on organization rules can be found in the [documentation](https://buildkite.com/docs/pipelines/rules).
	`),
		Attributes: map[string]resource_schema.Attribute{
			"id": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The GraphQL ID of the organization rule.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the organization rule.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"description": resource_schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The description of the organization rule. ",
			},
			"type": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The type of organization rule. ",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"value": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The JSON document that this organization rule implements. ",
			},
			"source_type": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The source resource type that this organization rule allows or denies to invoke its defined action. ",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"source_uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the resource that this organization rule allows or denies invocating its defined action. ",
			},
			"target_type": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The target resource type that this organization rule allows or denies the source to respective action. ",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"target_uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the target resource that this organization rule allows or denies invocation its respective action. ",
			},
			"effect": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Whether this organization rule allows or denies the action to take place between source and target resources. ",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"action": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The action defined between source and target resources. ",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (or *organizationRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan organizationRuleResourceModel

	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := or.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	var r *createOrganizationRuleResponse
	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		org, err := or.client.GetOrganizationID(ctx)
		if err == nil {
			log.Printf("Creating organization rule ...")
			r, err = createOrganizationRule(
				ctx,
				or.client.genqlient,
				*org,
				plan.Description.ValueStringPointer(),
				plan.Type.ValueString(),
				plan.Value.ValueString(),
			)
		}

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to create organization rule",
			fmt.Sprintf("Unable to create organization rule: %s ", err.Error()),
		)
		return
	}

	rule := r.RuleCreate.Rule.OrganizationRuleFields
	if rule.Id == "" {
		resp.Diagnostics.AddError("Missing organization rule ID", "Buildkite returned no rule ID. Check whether the rule exists before applying again.")
		return
	}

	// Keep the configured slug or UUID format. Read and Delete only need the rule ID,
	// so record it even if the response cannot identify both pipelines.
	state := organizationRuleState(rule, plan.Value.ValueString())
	state.recoverPipelineUUIDs(rule.Document)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	if state.SourceUUID.IsNull() || state.TargetUUID.IsNull() {
		resp.Diagnostics.AddError("Unable to obtain source/target UUIDs", fmt.Sprintf("Buildkite created rule %s but did not return both pipeline UUIDs.", rule.Id))
	}
}

func (or *organizationRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state organizationRuleResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := or.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()

	var apiResponse *getNodeResponse
	err := retry.RetryContext(requestCtx, timeouts, func() *retry.RetryError {
		var err error

		log.Printf("Reading organization rule with ID %s ...", state.ID.ValueString())
		apiResponse, err = getNode(requestCtx, or.client.genqlient, state.ID.ValueString())

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to read organization rule",
			fmt.Sprintf("Unable to read organization rule: %s", err.Error()),
		)
		return
	}

	// Convert fron Node to getNodeNodeRule type
	if organizationRule, ok := apiResponse.GetNode().(*getNodeNodeRule); ok {
		if organizationRule == nil {
			resp.Diagnostics.AddError(
				"Unable to get organization rule",
				"Error getting organization rule: nil response",
			)
			return
		}

		// Extract the UUID-based value JSON from the API document.
		apiValue, err := obtainValueJSON(organizationRule.Document)
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to read organization rule",
				fmt.Sprintf("Unable to read organization rule: %s", err.Error()),
			)
			return
		}

		// Preserve the user's value format (which may use slugs) if the underlying
		// pipelines and conditions haven't drifted. Otherwise use the API's UUID value.
		// NOTE: drift is only detected for source_pipeline, target_pipeline, and
		// conditions. If the API adds new value fields, this check may need updating.
		refreshed := organizationRuleState(organizationRule.OrganizationRuleFields, *apiValue)
		if ruleValuesMatch(state, refreshed) {
			refreshed.Value = state.Value
		}
		refreshed.recoverPipelineUUIDs(organizationRule.Document)

		resp.Diagnostics.Append(resp.State.Set(ctx, &refreshed)...)
	} else {
		// Remove from state if not found{{}}
		resp.Diagnostics.AddWarning("Organization rule not found", "Removing from state")
		resp.State.RemoveResource(ctx)
		return
	}
}

func (or *organizationRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (or *organizationRuleResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// Resource is being destroyed — nothing to do.
	if req.Plan.Raw.IsNull() || or.client == nil {
		return
	}

	var configValue types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("value"), &configValue)...)

	// Skip if value is unknown (first pass with unknowns) or null.
	if configValue.IsUnknown() || configValue.IsNull() {
		return
	}

	// Propagate state UUIDs when value is unchanged. We can't use UseStateForUnknown()
	// here because it fires even when value has unknown cross-resource refs, causing
	// "inconsistent final plan" errors during apply.
	var stateValue types.String
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("value"), &stateValue)...)
	}
	if !stateValue.IsNull() && !stateValue.IsUnknown() && stateValue.Equal(configValue) {
		var stateSourceUUID, stateTargetUUID types.String
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("source_uuid"), &stateSourceUUID)...)
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("target_uuid"), &stateTargetUUID)...)
		if !stateSourceUUID.IsNull() && !stateSourceUUID.IsUnknown() {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("source_uuid"), stateSourceUUID)...)
		}
		if !stateTargetUUID.IsNull() && !stateTargetUUID.IsUnknown() {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("target_uuid"), stateTargetUUID)...)
		}
		return
	}

	var valueMap map[string]interface{}
	if err := json.Unmarshal([]byte(configValue.ValueString()), &valueMap); err != nil {
		resp.Diagnostics.AddError(
			"Invalid organization rule value",
			fmt.Sprintf("Unable to parse value as JSON: %s", err.Error()),
		)
		return
	}

	timeout, diags := or.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Plan has no timeout of its own, so the slug lookups share the read timeout as one budget.
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Resolve pipeline slugs/UUIDs to set source_uuid/target_uuid in the plan.
	// The plan value itself stays as-is — the API accepts both formats.
	type pipelineRef struct {
		valueKey string
		planAttr path.Path
	}
	for _, ref := range []pipelineRef{
		{"source_pipeline", path.Root("source_uuid")},
		{"target_pipeline", path.Root("target_uuid")},
	} {
		raw, ok := valueMap[ref.valueKey].(string)
		if !ok || raw == "" {
			continue
		}

		var uuid string
		if isUUID(raw) {
			uuid = raw
		} else {
			qualifiedSlug := fmt.Sprintf("%s/%s", or.client.organization, raw)
			pipeline, err := getPipeline(requestCtx, or.client.genqlient, qualifiedSlug)
			if err != nil {
				resp.Diagnostics.AddError(
					"Unable to resolve pipeline slug",
					fmt.Sprintf("Failed to resolve %s %q: %s", ref.valueKey, raw, err.Error()),
				)
				return
			}
			if pipeline.Pipeline.Id == "" {
				resp.Diagnostics.AddError(
					"Unable to resolve pipeline slug",
					fmt.Sprintf("Pipeline not found for %s %q", ref.valueKey, raw),
				)
				return
			}
			uuid = pipeline.Pipeline.PipelineUuid
		}

		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, ref.planAttr, types.StringValue(uuid))...)
	}
}

func (or *organizationRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state organizationRuleResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := or.client.updateTimeout(ctx)

	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	var r *updateOrganizationRuleResponse
	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		org, err := or.client.GetOrganizationID(ctx)
		if err == nil {
			log.Printf("Updating organization rule with ID %s ...", state.ID.ValueString())
			r, err = updateOrganizationRule(ctx,
				or.client.genqlient,
				*org,
				state.ID.ValueString(),
				plan.Description.ValueStringPointer(),
				plan.Value.ValueString(),
			)
		}

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to update organization rule",
			fmt.Sprintf("Unable to update organization rule: %s", err.Error()),
		)
		return
	}

	// Obtain the source and target UUIDs of the created organization rule based on the API response.
	sourceUUID, targetUUID, err := obtainUpdateUUIDs(r)
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to update organization rule",
			fmt.Sprintf("Unable to obtain source/target UUIDs: %s ", err.Error()),
		)
		return
	}

	// Store the user's configured value (slug or UUID format) — see Create for rationale.
	updateOrganizationRuleUpdateState(&state, *r, *sourceUUID, *targetUUID, plan.Value.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (or *organizationRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state organizationRuleResourceModel
	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := or.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		org, err := or.client.GetOrganizationID(ctx)
		if err == nil {
			log.Printf("Deleting organization rule with ID %s ...", state.ID.ValueString())
			_, err = deleteOrganizationRule(
				ctx,
				or.client.genqlient,
				*org,
				state.ID.ValueString(),
			)
		}

		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to delete organization rule",
			fmt.Sprintf("Unable to delete organization rule: %s", err.Error()),
		)
		return
	}
}

func obtainUpdateUUIDs(r *updateOrganizationRuleResponse) (*string, *string, error) {
	var sourceUUID, targetUUID string

	// The provider will try and determine the source UUID based on type that is returned in the *updateOrganizationRuleResponse, notably
	// if it has been changed during a plan->apply sequence. This logic will switch based on the SourceType returned in the update
	// response and extract the UUID of the respective source based on this (i.e "PIPELINE").
	// Otherwise, the provider will create and throw an error stating that it cannot obtain the source type from the returned API response.
	// In all cases exhausted, the provider will throw an error stating that the rule's source type can't be determined after an update.

	switch r.RuleUpdate.Rule.SourceType {
	case "PIPELINE":
		if ruleCreateSourcePipeline, ok := r.RuleUpdate.Rule.Source.(*OrganizationRuleFieldsSourcePipeline); ok {
			sourceUUID = ruleCreateSourcePipeline.Uuid
		} else {
			return nil, nil, errors.New("error obtaining source type upon updating the organization rule")
		}
	default:
		// We can't determine the source type from the RuleUpdate object - return an error
		return nil, nil, errors.New("error determining source type upon updating the organization rule")
	}

	// Now, like above - the provider will try and determine the target UUID based on the *updateOrganizationRuleResponse. notably
	// if it has been changed during a plan->apply sequence. This logic will switch based on the TargetType returned in the update
	// response and extract the UUID of the respective target based on this (i.e "PIPELINE").
	// Otherwise, the provider will create and throw an error stating that it cannot obtain the target type from the returned API response.
	// In all cases exhausted, the provider will throw an error stating that the rule's target type can't be determined after an update.

	switch r.RuleUpdate.Rule.TargetType {
	case "PIPELINE":
		if ruleCreateTargetPipeline, ok := r.RuleUpdate.Rule.Target.(*OrganizationRuleFieldsTargetPipeline); ok {
			targetUUID = ruleCreateTargetPipeline.Uuid
		} else {
			return nil, nil, errors.New("error obtaining target type upon updating the organization rule")
		}
	default:
		// We can't determine the target type from the RuleUpdate object - return an error
		return nil, nil, errors.New("error determining target type upon updating the organization rule")
	}

	return &sourceUUID, &targetUUID, nil
}

func obtainReadUUIDs(nr getNodeNodeRule) (string, string) {
	var sourceUUID, targetUUID string

	switch nr.SourceType {
	case "PIPELINE":
		sourceUUID = nr.Source.(*OrganizationRuleFieldsSourcePipeline).Uuid
	}

	switch nr.TargetType {
	case "PIPELINE":
		targetUUID = nr.Target.(*OrganizationRuleFieldsTargetPipeline).Uuid
	}

	return sourceUUID, targetUUID
}

func ruleValuesMatch(state, refreshed organizationRuleResourceModel) bool {
	var stateMap, apiMap map[string]interface{}
	if err := json.Unmarshal([]byte(state.Value.ValueString()), &stateMap); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(refreshed.Value.ValueString()), &apiMap); err != nil {
		return false
	}

	// A UUID can be compared directly with the rule document. A slug needs a
	// live pipeline too: if it's gone, ModifyPlan must resolve the slug again.
	matches := func(prior, live types.String, key string) bool {
		uuid, ok := apiMap[key].(string)
		if !ok || !isUUID(uuid) {
			return false
		}
		return stateMap[key] == uuid || (prior.Equal(live) && live.ValueString() == uuid)
	}
	if !matches(state.SourceUUID, refreshed.SourceUUID, "source_pipeline") || !matches(state.TargetUUID, refreshed.TargetUUID, "target_pipeline") {
		return false
	}

	// Conditions may come back in a different order.
	stateConditions := extractRuleConditions(stateMap)
	apiConditions := extractRuleConditions(apiMap)

	if len(stateConditions) != len(apiConditions) {
		return false
	}

	seen := make(map[string]int, len(stateConditions))
	for _, c := range stateConditions {
		seen[c]++
	}
	for _, c := range apiConditions {
		seen[c]--
		if seen[c] < 0 {
			return false
		}
	}
	return true
}

func extractRuleConditions(m map[string]interface{}) []string {
	raw, ok := m["conditions"]
	if !ok || raw == nil {
		return nil
	}
	slice, ok := raw.([]interface{})
	if !ok {
		return nil
	}
	result := make([]string, 0, len(slice))
	for _, v := range slice {
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		result = append(result, string(b))
	}
	return result
}

func obtainValueJSON(document string) (*string, error) {
	var rd ruleDocument
	valueMap := make(map[string]interface{})

	// Unmarshall the API obtained document into a ruleDocument struct instance
	err := json.Unmarshal([]byte(document), &rd)
	if err != nil {
		return nil, errors.New("error unmarshalling the organization rule's JSON document")
	}

	// Unmarshall the ruleDocument's value into a [string]interface{} map
	err = json.Unmarshal([]byte(string(rd.Value)), &valueMap)
	if err != nil {
		return nil, errors.New("error unmarshalling the organization rule's value")
	}

	// Marshall the value map back into a byte slice (sorted)
	valueMarshalled, err := json.Marshal(valueMap)
	if err != nil {
		return nil, errors.New("error marshalling the organization rule's sorted value JSON")
	}

	// Convert and return sorted and serialized value string
	value := string(valueMarshalled)
	return &value, nil
}

func organizationRuleState(rule OrganizationRuleFields, value string) organizationRuleResourceModel {
	state := organizationRuleResourceModel{
		ID:          types.StringValue(rule.Id),
		UUID:        types.StringValue(rule.Uuid),
		Description: types.StringPointerValue(rule.Description),
		Type:        types.StringValue(rule.Type),
		Value:       types.StringValue(value),
		SourceType:  types.StringValue(string(rule.SourceType)),
		TargetType:  types.StringValue(string(rule.TargetType)),
		Effect:      types.StringValue(string(rule.Effect)),
		Action:      types.StringValue(string(rule.Action)),
	}
	if source, ok := rule.Source.(*OrganizationRuleFieldsSourcePipeline); ok && source.Uuid != "" {
		state.SourceUUID = types.StringValue(source.Uuid)
	}
	if target, ok := rule.Target.(*OrganizationRuleFieldsTargetPipeline); ok && target.Uuid != "" {
		state.TargetUUID = types.StringValue(target.Uuid)
	}
	return state
}

// The rule document stores UUIDs independently of the nullable pipeline lookups.
func (state *organizationRuleResourceModel) recoverPipelineUUIDs(document string) {
	if !state.SourceUUID.IsNull() && !state.TargetUUID.IsNull() {
		return
	}
	var doc struct {
		Value struct {
			Source string `json:"source_pipeline"`
			Target string `json:"target_pipeline"`
		} `json:"value"`
	}
	if json.Unmarshal([]byte(document), &doc) != nil {
		return
	}
	if state.SourceUUID.IsNull() && isUUID(doc.Value.Source) {
		state.SourceUUID = types.StringValue(doc.Value.Source)
	}
	if state.TargetUUID.IsNull() && isUUID(doc.Value.Target) {
		state.TargetUUID = types.StringValue(doc.Value.Target)
	}
}

func updateOrganizationRuleUpdateState(or *organizationRuleResourceModel, ruleUpdate updateOrganizationRuleResponse, sourceUUID, targetUUID, value string) {
	or.Description = types.StringPointerValue(ruleUpdate.RuleUpdate.Rule.Description)
	or.Value = types.StringValue(value)
	or.SourceUUID = types.StringValue(sourceUUID)
	or.TargetUUID = types.StringValue(targetUUID)
}
