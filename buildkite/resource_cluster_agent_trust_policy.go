package buildkite

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var trustPolicyUUID = stringvalidator.RegexMatches(uuidRegex, "must be a lowercase UUID")

type clusterAgentTrustPolicyResource struct{ client *Client }

type clusterAgentTrustPolicyModel struct {
	ID                  types.String `tfsdk:"id"`
	ClusterID           types.String `tfsdk:"cluster_id"`
	Name                types.String `tfsdk:"name"`
	OIDCAudience        types.String `tfsdk:"oidc_audience"`
	OIDCIssuer          types.String `tfsdk:"oidc_issuer"`
	OIDCSubject         types.String `tfsdk:"oidc_subject"`
	OIDCClaimConditions types.String `tfsdk:"oidc_claim_conditions"`
	Permissions         types.Set    `tfsdk:"permissions"`
	AllowedIPAddresses  types.String `tfsdk:"allowed_ip_addresses"`
	AllowAllQueues      types.Bool   `tfsdk:"allow_all_queues"`
	AllowedQueueIDs     types.Set    `tfsdk:"allowed_queue_ids"`
	Enabled             types.Bool   `tfsdk:"enabled"`
}

type clusterAgentTrustPolicy struct {
	ID                  string   `json:"id,omitempty"`
	OIDCAudience        string   `json:"oidc_audience,omitempty"`
	Name                string   `json:"name"`
	OIDCIssuer          string   `json:"oidc_issuer"`
	OIDCSubject         string   `json:"oidc_subject"`
	OIDCClaimConditions *string  `json:"oidc_claim_conditions"`
	Permissions         []string `json:"permissions"`
	AllowedIPAddresses  *string  `json:"allowed_ip_addresses"`
	AllowAllQueues      bool     `json:"allow_all_queues"`
	AllowedQueueIDs     []string `json:"allowed_queue_ids"`
	Enabled             bool     `json:"enabled"`
}

func newClusterAgentTrustPolicyResource() resource.Resource {
	return &clusterAgentTrustPolicyResource{}
}

func (*clusterAgentTrustPolicyResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster_agent_trust_policy"
}

func (r *clusterAgentTrustPolicyResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData != nil {
		r.client = req.ProviderData.(*Client)
	}
}

func (*clusterAgentTrustPolicyResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	empty := setdefault.StaticValue(types.SetValueMust(types.StringType, nil))
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages OIDC agent registration in a cluster. Requires agent trust policies to be enabled, permission to manage the cluster, and `read_clusters` and `write_clusters` API scopes. Destroying the policy prevents new registrations but leaves existing agents running. Revoke existing access separately through the UI or API.",
		Attributes: map[string]schema.Attribute{
			"cluster_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Cluster UUID. Use the cluster's `uuid`, not its GraphQL `id`. Changing it replaces the policy.",
				Validators:          []validator.String{trustPolicyUUID},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"id":                    schema.StringAttribute{Computed: true, MarkdownDescription: "Policy UUID.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"oidc_audience":         schema.StringAttribute{Computed: true, MarkdownDescription: "Audience URN to request from the OIDC issuer.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name":                  schema.StringAttribute{Required: true, MarkdownDescription: "Policy name."},
			"oidc_issuer":           schema.StringAttribute{Required: true, MarkdownDescription: "URL of the trusted OIDC issuer."},
			"oidc_subject":          schema.StringAttribute{Required: true, MarkdownDescription: "Subject to match. A `*` wildcard requires a literal character and `oidc_claim_conditions`."},
			"oidc_claim_conditions": schema.StringAttribute{Optional: true, MarkdownDescription: "CEL expression that token claims must satisfy."},
			"allowed_ip_addresses":  schema.StringAttribute{Optional: true, MarkdownDescription: "Allowed IP ranges in CIDR notation. Omit to allow any address."},
			"permissions":           schema.SetAttribute{ElementType: types.StringType, Optional: true, Computed: true, Default: empty, MarkdownDescription: "Agent permissions, such as `run_jobs`. Defaults to an empty set."},
			"allow_all_queues":      schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), MarkdownDescription: "Allow all queues in the cluster. Defaults to true."},
			"allowed_queue_ids": schema.SetAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				Computed:            true,
				Default:             empty,
				Validators:          []validator.Set{setvalidator.ValueStringsAre(trustPolicyUUID)},
				MarkdownDescription: "Queue UUIDs to allow when `allow_all_queues` is false. Defaults to an empty set.",
			},
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true), MarkdownDescription: "Allow new registrations using this policy. Defaults to true."},
		},
	}
}

func (*clusterAgentTrustPolicyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config clusterAgentTrustPolicyModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	for _, attribute := range []struct {
		name  string
		value types.String
	}{
		{name: "oidc_claim_conditions", value: config.OIDCClaimConditions},
		{name: "allowed_ip_addresses", value: config.AllowedIPAddresses},
	} {
		value := attribute.value.ValueString()
		if value != "" && strings.TrimSpace(value) == "" {
			resp.Diagnostics.AddAttributeError(path.Root(attribute.name), "Invalid optional restriction",
				fmt.Sprintf("%s must not contain only whitespace. Omit the attribute or use an empty string to clear the restriction.", attribute.name))
		}
	}

	subject := config.OIDCSubject.ValueString()
	if !config.OIDCSubject.IsUnknown() && (strings.TrimSpace(strings.ReplaceAll(subject, "*", "")) == "" || strings.ContainsAny(subject, `?{}[\`)) {
		resp.Diagnostics.AddAttributeError(path.Root("oidc_subject"), "Invalid OIDC subject", "Include at least one non-whitespace literal character and use only * as a wildcard.")
	}

	if strings.Contains(subject, "*") && !config.OIDCClaimConditions.IsUnknown() && strings.TrimSpace(config.OIDCClaimConditions.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(path.Root("oidc_claim_conditions"), "Wildcard subject requires a CEL condition", "Set oidc_claim_conditions to restrict the claims accepted for this subject.")
	}

	if !config.AllowAllQueues.IsUnknown() && (config.AllowAllQueues.IsNull() || config.AllowAllQueues.ValueBool()) && len(config.AllowedQueueIDs.Elements()) > 0 {
		resp.Diagnostics.AddAttributeError(path.Root("allow_all_queues"), "Conflicting queue access", "Set allow_all_queues to false when specifying allowed_queue_ids.")
	}
}

func (m clusterAgentTrustPolicyModel) endpoint(c *Client) string {
	base := fmt.Sprintf("/v2/organizations/%s/clusters/%s/agent-trust-policies", c.organization, m.ClusterID.ValueString())
	if m.ID.ValueString() != "" {
		return base + "/" + m.ID.ValueString()
	}

	return base
}

func (m clusterAgentTrustPolicyModel) save(ctx context.Context, policy clusterAgentTrustPolicy, state *tfsdk.State, diags *diag.Diagnostics) {
	m.ID = types.StringValue(policy.ID)
	m.Name = types.StringValue(policy.Name)
	m.OIDCAudience = types.StringValue(policy.OIDCAudience)
	m.OIDCIssuer = types.StringValue(policy.OIDCIssuer)
	m.OIDCSubject = types.StringValue(policy.OIDCSubject)
	m.OIDCClaimConditions = refreshedStringValue(m.OIDCClaimConditions, policy.OIDCClaimConditions)
	m.AllowedIPAddresses = refreshedStringValue(m.AllowedIPAddresses, policy.AllowedIPAddresses)
	m.AllowAllQueues = types.BoolValue(policy.AllowAllQueues)
	m.Enabled = types.BoolValue(policy.Enabled)
	var d diag.Diagnostics
	m.Permissions, d = types.SetValueFrom(ctx, types.StringType, policy.Permissions)
	diags.Append(d...)
	m.AllowedQueueIDs, d = types.SetValueFrom(ctx, types.StringType, policy.AllowedQueueIDs)
	diags.Append(d...)
	diags.Append(state.Set(ctx, &m)...)
}

func (r *clusterAgentTrustPolicyResource) write(ctx context.Context, method string, plan tfsdk.Plan, state *tfsdk.State, diags *diag.Diagnostics) {
	var m clusterAgentTrustPolicyModel
	diags.Append(plan.Get(ctx, &m)...)
	if diags.HasError() {
		return
	}

	// PATCH needs explicit nulls and empty arrays to clear previous restrictions.
	body := clusterAgentTrustPolicy{
		Name:                m.Name.ValueString(),
		OIDCIssuer:          m.OIDCIssuer.ValueString(),
		OIDCSubject:         m.OIDCSubject.ValueString(),
		OIDCClaimConditions: m.OIDCClaimConditions.ValueStringPointer(),
		AllowedIPAddresses:  m.AllowedIPAddresses.ValueStringPointer(),
		AllowAllQueues:      m.AllowAllQueues.ValueBool(),
		Enabled:             m.Enabled.ValueBool(),
	}
	diags.Append(m.Permissions.ElementsAs(ctx, &body.Permissions, false)...)
	diags.Append(m.AllowedQueueIDs.ElementsAs(ctx, &body.AllowedQueueIDs, false)...)
	if diags.HasError() {
		return
	}

	var policy clusterAgentTrustPolicy
	if err := r.client.makeRequest(ctx, method, m.endpoint(r.client), body, &policy); err != nil {
		diags.AddError("Unable to save agent trust policy", apiValidationErrorDetail(err))
		return
	}

	m.save(ctx, policy, state, diags)
}

func (r *clusterAgentTrustPolicyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	timeout, diags := r.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := mutationContext(ctx, timeout)
	defer cancel()
	r.write(ctx, http.MethodPost, req.Plan, &resp.State, &resp.Diagnostics)
}

func (r *clusterAgentTrustPolicyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	timeout, diags := r.client.updateTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := mutationContext(ctx, timeout)
	defer cancel()
	r.write(ctx, http.MethodPatch, req.Plan, &resp.State, &resp.Diagnostics)
}

func (r *clusterAgentTrustPolicyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m clusterAgentTrustPolicyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var policy clusterAgentTrustPolicy
	if err := r.client.makeRequest(ctx, http.MethodGet, m.endpoint(r.client), nil, &policy); err != nil {
		if isAPIStatus(err, http.StatusNotFound) {
			resp.State.RemoveResource(ctx)
			return
		}

		resp.Diagnostics.AddError("Unable to read agent trust policy", err.Error())
		return
	}

	m.save(ctx, policy, &resp.State, &resp.Diagnostics)
}

func (r *clusterAgentTrustPolicyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m clusterAgentTrustPolicyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	timeout, diags := r.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	ctx, cancel := mutationContext(ctx, timeout)
	defer cancel()
	if err := r.client.makeRequest(ctx, http.MethodDelete, m.endpoint(r.client), nil, nil); err != nil && !isAPIStatus(err, http.StatusNotFound) {
		resp.Diagnostics.AddError("Unable to delete agent trust policy", err.Error())
	}
}

func (*clusterAgentTrustPolicyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	clusterID, id, ok := strings.Cut(req.ID, "/")
	if !ok || !isUUID(clusterID) || !isUUID(id) {
		resp.Diagnostics.AddError("Invalid agent trust policy import ID", "Use the cluster and policy UUIDs in the form cluster_id/policy_id.")
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_id"), clusterID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}
