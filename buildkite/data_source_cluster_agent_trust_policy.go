package buildkite

import (
	"context"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type clusterAgentTrustPolicyDatasource struct{ client *Client }

func newClusterAgentTrustPolicyDatasource() datasource.DataSource {
	return &clusterAgentTrustPolicyDatasource{}
}

func (*clusterAgentTrustPolicyDatasource) Metadata(ctx context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster_agent_trust_policy"
}

func (d *clusterAgentTrustPolicyDatasource) Configure(ctx context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData != nil {
		d.client = req.ProviderData.(*Client)
	}
}

func (*clusterAgentTrustPolicyDatasource) Schema(ctx context.Context, req datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads an agent trust policy by cluster and policy UUID. Requires the `read_clusters` scope and permission to manage the cluster.",
		Attributes: map[string]schema.Attribute{
			"cluster_id":            schema.StringAttribute{Required: true, Validators: []validator.String{trustPolicyUUID}, MarkdownDescription: "Cluster UUID."},
			"id":                    schema.StringAttribute{Required: true, Validators: []validator.String{trustPolicyUUID}, MarkdownDescription: "Policy UUID."},
			"name":                  schema.StringAttribute{Computed: true, MarkdownDescription: "Policy name."},
			"oidc_audience":         schema.StringAttribute{Computed: true, MarkdownDescription: "Audience URN to request from the OIDC issuer."},
			"oidc_issuer":           schema.StringAttribute{Computed: true, MarkdownDescription: "Trusted OIDC issuer URL."},
			"oidc_subject":          schema.StringAttribute{Computed: true, MarkdownDescription: "Subject to match."},
			"oidc_claim_conditions": schema.StringAttribute{Computed: true, MarkdownDescription: "CEL expression that token claims must satisfy."},
			"permissions":           schema.SetAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "Agent permissions."},
			"allowed_ip_addresses":  schema.StringAttribute{Computed: true, MarkdownDescription: "Allowed IP ranges in CIDR notation."},
			"allow_all_queues":      schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the policy allows all queues."},
			"allowed_queue_ids":     schema.SetAttribute{Computed: true, ElementType: types.StringType, MarkdownDescription: "Allowed queue UUIDs."},
			"enabled":               schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the policy allows new registrations."},
		},
	}
}

func (d *clusterAgentTrustPolicyDatasource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m clusterAgentTrustPolicyModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var policy clusterAgentTrustPolicy
	if err := d.client.makeRequest(ctx, http.MethodGet, m.endpoint(d.client), nil, &policy); err != nil {
		resp.Diagnostics.AddError("Unable to read agent trust policy", err.Error())
		return
	}

	m.save(ctx, policy, &resp.State, &resp.Diagnostics)
}
