package buildkite

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resourceschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	defaultGraphqlEndpoint = "https://graphql.buildkite.com/v1"
	defaultOAuthEndpoint   = "https://buildkite.com/oauth/token"
	defaultRestEndpoint    = "https://api.buildkite.com"

	DefaultTimeout               = 180 * time.Second
	DefaultRetryMaxAttempts      = 10
	DefaultRetryWaitMinSeconds   = 15
	DefaultRetryWaitMaxSeconds   = 180
	DefaultGraphQLWaitMaxSeconds = 600
)

const (
	SchemaKeyOrganization     = "organization"
	SchemaKeyAPIToken         = "api_token"
	SchemaKeyGraphqlURL       = "graphql_url"
	SchemaKeyRestURL          = "rest_url"
	SchemaKeyWorkloadIdentity = "workload_identity"
)

type terraformProvider struct {
	version                 string
	archivePipelineOnDelete bool
}

type providerModel struct {
	ApiToken                types.String   `tfsdk:"api_token"`
	ArchivePipelineOnDelete types.Bool     `tfsdk:"archive_pipeline_on_delete"`
	GraphqlUrl              types.String   `tfsdk:"graphql_url"`
	MaxRetries              types.Int64    `tfsdk:"max_retries"`
	OAuthURL                types.String   `tfsdk:"oauth_url"`
	Organization            types.String   `tfsdk:"organization"`
	RestURL                 types.String   `tfsdk:"rest_url"`
	Timeouts                timeouts.Value `tfsdk:"timeouts"`
	WorkloadIdentity        types.Object   `tfsdk:"workload_identity"`
}

type providerWorkloadIdentityModel struct {
	ClientID      types.String `tfsdk:"client_id"`
	OIDCTokenFile types.String `tfsdk:"oidc_token_file"`
	Scopes        types.Set    `tfsdk:"scopes"`
	Lifetime      types.Int64  `tfsdk:"lifetime"`
}

func (tf *terraformProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var data providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	tf.archivePipelineOnDelete = data.ArchivePipelineOnDelete.ValueBool()

	apiToken := os.Getenv("BUILDKITE_API_TOKEN")
	graphqlUrl := defaultGraphqlEndpoint
	organization := getenv("BUILDKITE_ORGANIZATION_SLUG")
	restURL := defaultRestEndpoint

	if data.ApiToken.ValueString() != "" {
		apiToken = data.ApiToken.ValueString()
	}
	if data.GraphqlUrl.ValueString() != "" {
		graphqlUrl = data.GraphqlUrl.ValueString()
	} else if v, ok := os.LookupEnv("BUILDKITE_GRAPHQL_URL"); ok {
		graphqlUrl = v
	}
	if data.Organization.ValueString() != "" {
		organization = data.Organization.ValueString()
	}
	if data.RestURL.ValueString() != "" {
		restURL = data.RestURL.ValueString()
	} else if v, ok := os.LookupEnv("BUILDKITE_REST_URL"); ok {
		restURL = v
	}

	maxRetries := DefaultRetryMaxAttempts
	if !data.MaxRetries.IsNull() {
		maxRetries = int(data.MaxRetries.ValueInt64())
	}

	apiToken = strings.TrimSpace(apiToken)
	ua := userAgent("buildkite", tf.version, req.TerraformVersion)
	tokenFunc := configureWorkloadIdentity(ctx, data, apiToken, ua, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	config := clientConfig{
		apiToken:   apiToken,
		tokenFunc:  tokenFunc,
		graphqlURL: strings.TrimSpace(graphqlUrl),
		org:        strings.TrimSpace(organization),
		restURL:    strings.TrimSpace(restURL),
		timeouts:   data.Timeouts,
		userAgent:  ua,
		maxRetries: maxRetries,
	}
	client := NewClient(&config)

	resp.ResourceData = client
	resp.DataSourceData = client
}

func userAgent(providerName, providerVersion, tfVersion string) string {
	userAgentHeader := fmt.Sprintf("Terraform/%s (+https://www.terraform.io)", tfVersion)
	if providerName != "" {
		userAgentHeader += " " + providerName
		if providerVersion != "" {
			userAgentHeader += "/" + providerVersion
		}
	}

	if addDetails := os.Getenv("TF_APPEND_USER_AGENT"); addDetails != "" {
		addDetails = strings.TrimSpace(addDetails)
		if len(addDetails) > 0 {
			userAgentHeader += " " + addDetails
			log.Printf("[DEBUG] Using modified User-Agent: %s", userAgentHeader)
		}
	}

	return userAgentHeader
}

func (*terraformProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newClusterAgentImageDatasource,
		newClusterAgentTrustPolicyDatasource,
		newClusterDatasource,
		newClusterNetworkRangesDatasource,
		newClustersDatasource,
		newMetaDatasource,
		newOrganizationDatasource,
		newOrganizationMemberDatasource,
		newOrganizationMembersDatasource,
		newOrganizationRuleDatasource,
		newPipelineDatasource,
		newPipelineTemplateDatasource,
		newPipelinesDatasource,
		newPortalDatasource,
		newPortalsDatasource,
		newRegistryDatasource,
		newSignedPipelineStepsDataSource,
		newTeamDatasource,
		newTeamsDatasource,
		newTestSuiteDatasource,
	}
}

func (tf *terraformProvider) Metadata(ctx context.Context, req provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "buildkite"
	resp.Version = tf.version
}

func (tf *terraformProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newAgentTokenResource,
		newClusterAgentImageResource,
		newClusterAgentTokenResource,
		newClusterAgentTrustPolicyResource,
		newClusterCacheRegistryResource,
		newClusterMaintainerResource,
		newClusterQueueResource,
		newClusterResource,
		newClusterSecretResource,
		newDefaultQueueClusterResource,
		newDeployableResource,
		newNotificationServiceResource,
		newOrganizationBannerResource,
		newOrganizationMembershipResource,
		newOrganizationPipelineSettingsResource,
		newOrganizationRuleResource,
		newOrganizationResource,
		newPipelineScheduleResource,
		newPipelineTeamResource,
		newPipelineWebhookResource,
		newPipelineWebhookTriggerResource,
		newPipelineTemplateResource,
		newPipelineResource(&tf.archivePipelineOnDelete),
		newPortalResource,
		newRegistryResource,
		newReleaseResourceResource,
		newSignedPipelineStepsResource,
		newTeamMemberResource,
		newTeamRegistryResource,
		newTeamResource,
		newTestSuiteResource,
		newTestSuiteTeamResource,
		newTestSuiteWorkflowResource,
		newWorkloadIdentityResource,
	}
}

func (*terraformProvider) Schema(ctx context.Context, req provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: heredoc.Doc(`
			This provider can be used to manage resources on [buildkite.com](https://buildkite.com).
		`),
		Attributes: map[string]schema.Attribute{
			SchemaKeyOrganization: schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The Buildkite organization slug. This can be found on the [settings](https://buildkite.com/organizations/~/settings) page. If not provided, the value is taken from the `BUILDKITE_ORGANIZATION_SLUG` environment variable.",
			},
			SchemaKeyAPIToken: schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "API token with GraphQL access and `write_pipelines`, `read_pipelines`, `write_suites`, `read_notification_services`, `write_notification_services`, `read_organization_settings`, `write_organization_settings`, `read_clusters`, and `write_clusters` REST API scopes. The `buildkite_organization` resource and data source both read the organization API settings endpoint, so both need `read_organization_settings`; only the resource needs `write_organization_settings`. The `buildkite_cluster_agent_image` resource needs both `read_clusters` and `write_clusters`; its data source needs only `read_clusters`. Both require permission to manage the cluster. The `buildkite_workload_identity` resource needs `read_workload_identities`, `write_workload_identities`, and `delete_workload_identities`, and an organization administrator's token. You can generate a token from [your settings page](https://buildkite.com/user/api-access-tokens/new?description=terraform&scopes[]=write_pipelines&scopes[]=write_suites&scopes[]=read_pipelines&scopes[]=read_notification_services&scopes[]=write_notification_services&scopes[]=read_organization_settings&scopes[]=write_organization_settings&scopes[]=read_clusters&scopes[]=write_clusters&scopes[]=graphql). If not provided, the value is taken from the `BUILDKITE_API_TOKEN` environment variable. Conflicts with `workload_identity`.",
				Sensitive:           true,
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.MatchRoot(SchemaKeyWorkloadIdentity)),
				},
			},
			SchemaKeyGraphqlURL: schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Base URL for the GraphQL API to use. If not provided, the value is taken from the `BUILDKITE_GRAPHQL_URL` environment variable.",
			},
			"oauth_url": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "URL for the OAuth token endpoint to use when exchanging workload identity tokens. Defaults to `https://buildkite.com/oauth/token`. If not provided, the value is taken from the `BUILDKITE_OAUTH_URL` environment variable.",
			},
			SchemaKeyRestURL: schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Base URL for the REST API to use. If not provided, the value is taken from the `BUILDKITE_REST_URL` environment variable.",
			},
			"archive_pipeline_on_delete": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Enable this to archive pipelines when destroying the resource. This is opposed to completely deleting pipelines.",
			},
			"max_retries": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Maximum number of retry attempts for retryable HTTP requests. Defaults to 10. The waits between attempts count against the applicable `timeouts` value, so raising this alone does not necessarily produce more attempts.",
			},
			"timeouts": providerTimeoutsAttribute(ctx),
		},
		Blocks: map[string]schema.Block{
			SchemaKeyWorkloadIdentity: schema.SingleNestedBlock{
				MarkdownDescription: "Authenticate with [workload identity federation](https://buildkite.com/docs/apis/workload-identity-federation) by exchanging an OIDC token for a short-lived Buildkite API token and renewing it before it expires. Conflicts with `api_token` and `BUILDKITE_API_TOKEN`.",
				Attributes: map[string]schema.Attribute{
					"client_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "The Client ID of the Buildkite workload identity. If not provided, the value is taken from the `BUILDKITE_WORKLOAD_IDENTITY_CLIENT_ID` environment variable.",
						Validators: []validator.String{
							stringvalidator.LengthAtLeast(1),
							noSurroundingWhitespace(),
						},
					},
					"oidc_token_file": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Path to a file containing an OIDC token to exchange (optionally prefixed with `file://`), re-read before each exchange. If not provided, the value is taken from the `BUILDKITE_OIDC_TOKEN_FILE` environment variable, or requested automatically via `buildkite-agent api request-token` when running in a Buildkite job on `buildkite-agent` v4.23.0 or later. OIDC tokens carrying a `jti` claim (including Buildkite agent and GitHub Actions tokens) are single-use, so an external process must write a fresh token to this file before each exchange, including between the plan and apply phases of `terraform apply`, on retries, and before renewals.",
						Validators: []validator.String{
							stringvalidator.LengthAtLeast(1),
							noSurroundingWhitespace(),
						},
					},
					"scopes": schema.SetAttribute{
						Optional:            true,
						ElementType:         types.StringType,
						MarkdownDescription: "API token scopes to request when exchanging the OIDC token. Must be a subset of the workload identity's `grantable_token_scopes`. If not provided, the workload identity's `default_token_scopes` are used.",
						Validators: []validator.Set{
							setvalidator.NoNullValues(),
							setvalidator.ValueStringsAre(
								stringvalidator.LengthAtLeast(1),
								noSurroundingWhitespace(),
							),
						},
					},
					"lifetime": schema.Int64Attribute{
						Optional:            true,
						MarkdownDescription: "Requested lifetime of the exchanged API token in seconds (`1` to `3600`), up to the workload identity's `max_token_ttl_seconds`. If not provided, the workload identity's maximum token lifetime is used.",
						Validators: []validator.Int64{
							int64validator.Between(1, 3600),
						},
					},
				},
			},
		},
	}
}

// providerTimeoutsAttribute is the framework's timeouts block with a description of the default and
// of what a non-positive value means, which the framework's own descriptions do not cover.
func providerTimeoutsAttribute(ctx context.Context) resourceschema.SingleNestedAttribute {
	attribute := timeouts.AttributesAll(ctx).(resourceschema.SingleNestedAttribute)
	attribute.MarkdownDescription = "Time limits for each kind of operation. Each defaults to 3 minutes when unset. A value of `\"0s\"` or a negative duration is treated as unset, so the default applies."

	return attribute
}

// New is a helper function to simplify provider server and testing implementation.
func New(version string) provider.Provider {
	return &terraformProvider{
		version: version,
	}
}
