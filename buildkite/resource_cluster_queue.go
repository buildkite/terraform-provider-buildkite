package buildkite

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework-validators/boolvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resource_schema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

const (
	// Available instance shapes
	MacARM64InstanceM4Medium  string = "MACOS_ARM64_M4_6X28"
	MacARM64InstanceM4Large   string = "MACOS_ARM64_M4_12X56"
	LinuxAMD64InstanceSmall   string = "LINUX_AMD64_2X4"
	LinuxAMD64InstanceMedium  string = "LINUX_AMD64_4X16"
	LinuxAMD64InstanceLarge   string = "LINUX_AMD64_8X32"
	LinuxAMD64InstanceXLarge  string = "LINUX_AMD64_16X64"
	LinuxAMD64InstanceXXLarge string = "LINUX_AMD64_32X128"
	LinuxAMD64Instance3XLarge string = "LINUX_AMD64_64X256"
	LinuxARM64InstanceSmall   string = "LINUX_ARM64_2X4"
	LinuxARM64InstanceMedium  string = "LINUX_ARM64_4X16"
	LinuxARM64InstanceLarge   string = "LINUX_ARM64_8X32"
	LinuxARM64InstanceXLarge  string = "LINUX_ARM64_16X64"
	LinuxARM64InstanceXXLarge string = "LINUX_ARM64_32X128"
	LinuxARM64Instance3XLarge string = "LINUX_ARM64_64X256"

	// Available macOS versions
	MacOSSonoma  string = "SONOMA"
	MacOSSequoia string = "SEQUOIA"
	MacOSTahoe   string = "TAHOE"

	RetryAgentAffinityPreferWarmest   string = "prefer-warmest"
	RetryAgentAffinityPreferDifferent string = "prefer-different"
)

var MacInstanceShapes = []string{
	MacARM64InstanceM4Medium,
	MacARM64InstanceM4Large,
}

var LinuxInstanceShapes = []string{
	LinuxAMD64InstanceSmall,
	LinuxAMD64InstanceMedium,
	LinuxAMD64InstanceLarge,
	LinuxAMD64InstanceXLarge,
	LinuxAMD64InstanceXXLarge,
	LinuxAMD64Instance3XLarge,
	LinuxARM64InstanceSmall,
	LinuxARM64InstanceMedium,
	LinuxARM64InstanceLarge,
	LinuxARM64InstanceXLarge,
	LinuxARM64InstanceXXLarge,
	LinuxARM64Instance3XLarge,
}

var MacOSVersions = []string{
	MacOSSonoma,
	MacOSSequoia,
	MacOSTahoe,
}

type clusterQueueResourceModel struct {
	Id                 types.String              `tfsdk:"id"`
	Uuid               types.String              `tfsdk:"uuid"`
	ClusterId          types.String              `tfsdk:"cluster_id"`
	ClusterUuid        types.String              `tfsdk:"cluster_uuid"`
	Key                types.String              `tfsdk:"key"`
	Description        types.String              `tfsdk:"description"`
	DispatchPaused     types.Bool                `tfsdk:"dispatch_paused"`
	RetryAgentAffinity types.String              `tfsdk:"retry_agent_affinity"`
	UseGithubAppToken  types.Bool                `tfsdk:"use_github_app_token"`
	HostedAgents       *hostedAgentResourceModel `tfsdk:"hosted_agents"`
}

type hostedAgentResourceModel struct {
	Mac           *macConfigModel   `tfsdk:"mac"`
	Linux         *linuxConfigModel `tfsdk:"linux"`
	InstanceShape types.String      `tfsdk:"instance_shape"`
}

type macConfigModel struct {
	XcodeVersion types.String `tfsdk:"xcode_version"`
	MacosVersion types.String `tfsdk:"macos_version"`
}

type linuxConfigModel struct {
	ImageAgentRef types.String `tfsdk:"agent_image_ref"`
}

type clusterQueueResource struct {
	client *Client
}

func newClusterQueueResource() resource.Resource {
	return &clusterQueueResource{}
}

func (clusterQueueResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster_queue"
}

func (cq *clusterQueueResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	cq.client = req.ProviderData.(*Client)
}

func (clusterQueueResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = resource_schema.Schema{
		MarkdownDescription: "A Cluster Queue is a queue belonging to a specific Cluster for its Agents to target builds on. ",
		Attributes: map[string]resource_schema.Attribute{
			"id": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The GraphQL ID of the cluster queue.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the cluster queue.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cluster_uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the cluster this queue belongs to.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"cluster_id": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The ID of the cluster that this cluster queue belongs to.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"key": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The key of the cluster queue.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"description": resource_schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "A description for the cluster queue.",
			},
			"dispatch_paused": resource_schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The dispatch state of a cluster queue.",
				Default:             booldefault.StaticBool(false),
			},
			"retry_agent_affinity": resource_schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Specifies which agent should be preferred when a job is retried. Valid values are `prefer-warmest` (prefer agents that have recently finished jobs) and `prefer-different` (prefer a different agent if available). Defaults to `prefer-warmest`.",
				Default:             stringdefault.StaticString(RetryAgentAffinityPreferWarmest),
				Validators: []validator.String{
					stringvalidator.OneOf(RetryAgentAffinityPreferWarmest, RetryAgentAffinityPreferDifferent),
				},
			},
			"use_github_app_token": resource_schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Whether jobs on this self-hosted queue check out GitHub repositories with a short-lived, Buildkite-issued GitHub App token, as hosted queues do, instead of a long-lived credential on the agent. Only applies to self-hosted queues, so it cannot be set alongside `hosted_agents`. When omitted, the queue's current setting is left unchanged.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseNonNullStateForUnknown(),
				},
				Validators: []validator.Bool{
					boolvalidator.ConflictsWith(path.MatchRoot("hosted_agents")),
				},
			},
			"hosted_agents": resource_schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Control the settings for the Buildkite hosted agents.",
				Validators: []validator.Object{
					&hostedAgentValidator{},
				},
				PlanModifiers: []planmodifier.Object{
					objectplanmodifier.RequiresReplaceIf(func(ctx context.Context, or planmodifier.ObjectRequest, rrifr *objectplanmodifier.RequiresReplaceIfFuncResponse) {
						var data *struct {
							Mac           types.Object `tfsdk:"mac"`
							Linux         types.Object `tfsdk:"linux"`
							InstanceShape types.String `tfsdk:"instance_shape"`
						}

						rrifr.Diagnostics.Append(or.ConfigValue.As(ctx, &data, basetypes.ObjectAsOptions{})...)

						if rrifr.Diagnostics.HasError() {
							return
						}

						// If the hosted_agents attribute is added or removed e.g., change from a Hosted Agent to Self-Hosted Agent Queue
						if or.StateValue.IsNull() && !or.PlanValue.IsNull() || or.ConfigValue.IsNull() {
							rrifr.RequiresReplace = true
							return
						}

						rrifr.RequiresReplace = false
					}, "Recreates the resource if the hosted_agents attribute is added or removed.", "Recreates the resource if the hosted_agents attribute is added or removed."),
				},
				Attributes: map[string]resource_schema.Attribute{
					"mac": resource_schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]resource_schema.Attribute{
							"xcode_version": resource_schema.StringAttribute{
								Required:    true,
								Description: "Required selection of a specific XCode version to be selected for jobs in the queue to have available. Please note that this value is currently experimental and may not function as expected.",
							},
							"macos_version": resource_schema.StringAttribute{
								Optional:    true,
								Computed:    true,
								Description: "The macOS version available to jobs in this queue. Buildkite selects the current default when this is omitted. This setting is experimental and may not work as expected.",
								PlanModifiers: []planmodifier.String{
									stringplanmodifier.UseStateForUnknown(),
								},
							},
						},
					},
					"linux": resource_schema.SingleNestedAttribute{
						Optional: true,
						Attributes: map[string]resource_schema.Attribute{
							"agent_image_ref": resource_schema.StringAttribute{
								Required:    true,
								Description: "A URL reference to a container image that will be used for jobs running within the queue. This URL is required to be publicly available, or pushed to the internal registry available within the cluster. Please note that this value is currently experimental and in preview. Please contact support@buildkite.com to enable this functionality for your organization.",
							},
						},
					},
					"instance_shape": resource_schema.StringAttribute{
						Required: true,
						MarkdownDescription: heredoc.Doc(`
								The instance shape to use for the Hosted Agent cluster queue. This can be a MacOS instance shape or a Linux instance shape.
								Valid values are:
								- ` + strings.Join(MacInstanceShapes, "\n								- ") + `
								- ` + strings.Join(LinuxInstanceShapes, "\n								- ") + `
							`),
						Validators: []validator.String{
							stringvalidator.OneOf(
								append(MacInstanceShapes, LinuxInstanceShapes...)...,
							),
						},
					},
				},
			},
		},
	}
}

func (cq *clusterQueueResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, state clusterQueueResourceModel

	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := cq.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	createCtx, cancel := mutationContext(ctx, timeout)
	defer cancel()

	hosted := (*HostedAgentsQueueSettingsCreateInput)(nil)
	if plan.HostedAgents != nil {
		hosted = &HostedAgentsQueueSettingsCreateInput{
			InstanceShape: HostedAgentInstanceShapeName(plan.HostedAgents.InstanceShape.ValueString()),
		}

		if plan.HostedAgents.Linux != nil {
			hosted.PlatformSettings = HostedAgentsPlatformSettingsInput{
				Linux: &HostedAgentsLinuxPlatformSettingsInput{
					AgentImageRef: plan.HostedAgents.Linux.ImageAgentRef.ValueStringPointer(),
				},
			}
		} else if plan.HostedAgents.Mac != nil {
			hosted.PlatformSettings = HostedAgentsPlatformSettingsInput{
				Macos: &HostedAgentsMacosPlatformSettingsInput{
					XcodeVersion: plan.HostedAgents.Mac.XcodeVersion.ValueStringPointer(),
				},
			}

			if !plan.HostedAgents.Mac.MacosVersion.IsNull() && !plan.HostedAgents.Mac.MacosVersion.IsUnknown() {
				version := HostedAgentMacOSVersion(plan.HostedAgents.Mac.MacosVersion.ValueString())
				hosted.PlatformSettings.Macos.MacosVersion = &version
			}
		}
	}

	org, err := cq.client.GetOrganizationID(createCtx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to get organization ID", fmt.Sprintf("Failed to get organization ID: %s", err.Error()))
		return
	}

	// Left out of the mutation when unset, so the queue takes the API's default
	var useGithubAppToken *bool
	if !plan.UseGithubAppToken.IsUnknown() {
		useGithubAppToken = plan.UseGithubAppToken.ValueBoolPointer()
	}

	log.Printf("Creating cluster queue with key %s into cluster %s ...", plan.Key.ValueString(), plan.ClusterId.ValueString())
	r, err := createClusterQueue(createCtx,
		cq.client.genqlient,
		*org,
		plan.ClusterId.ValueString(),
		plan.Key.ValueString(),
		plan.Description.ValueStringPointer(),
		hosted,
		useGithubAppToken,
	)
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to create Cluster Queue",
			fmt.Sprintf("Unable to create Cluster Queue: %s", err.Error()),
		)
		return
	}

	state.Id = types.StringValue(r.ClusterQueueCreate.ClusterQueue.Id)
	state.Uuid = types.StringValue(r.ClusterQueueCreate.ClusterQueue.Uuid)
	state.ClusterId = plan.ClusterId
	state.ClusterUuid = types.StringValue(r.ClusterQueueCreate.ClusterQueue.Cluster.Uuid)
	state.Key = types.StringValue(r.ClusterQueueCreate.ClusterQueue.Key)
	state.Description = types.StringPointerValue(r.ClusterQueueCreate.ClusterQueue.Description)
	state.UseGithubAppToken = types.BoolValue(r.ClusterQueueCreate.ClusterQueue.UseGithubAppToken)

	// The mutation creates the queue dispatching, and on the API's own retry_agent_affinity default.
	// The calls further down move it off both if the plan asked for something else, and each records
	// its own result, so what is recorded here is what a queue looks like when none of them ran.
	state.DispatchPaused = types.BoolValue(false)
	state.RetryAgentAffinity = types.StringValue(RetryAgentAffinityPreferWarmest)

	// The create response already carries the hosted agent settings, so this belongs with the rest
	// of what the mutation applied rather than after the calls that can fail. Recording it late used
	// to leave hosted_agents null in state for a queue that has it, which reads to the RequiresReplaceIf
	// above as the attribute having been added, and plans a replace for a queue that only needed a retry.
	if plan.HostedAgents != nil {
		state.HostedAgents = &hostedAgentResourceModel{
			InstanceShape: types.StringValue(string(r.ClusterQueueCreate.ClusterQueue.HostedAgents.InstanceShape.Name)),
		}
		if plan.HostedAgents.Linux != nil {
			state.HostedAgents.Linux = &linuxConfigModel{
				ImageAgentRef: types.StringValue(r.ClusterQueueCreate.ClusterQueue.HostedAgents.PlatformSettings.Linux.AgentImageRef),
			}
		}
		if plan.HostedAgents.Mac != nil {
			if r.ClusterQueueCreate.ClusterQueue.HostedAgents.PlatformSettings.Macos.MacosVersion == nil {
				state.HostedAgents.Mac = &macConfigModel{
					XcodeVersion: types.StringValue(r.ClusterQueueCreate.ClusterQueue.HostedAgents.PlatformSettings.Macos.XcodeVersion),
				}
			} else {
				state.HostedAgents.Mac = &macConfigModel{
					XcodeVersion: types.StringValue(r.ClusterQueueCreate.ClusterQueue.HostedAgents.PlatformSettings.Macos.XcodeVersion),
					MacosVersion: types.StringValue(string(*r.ClusterQueueCreate.ClusterQueue.HostedAgents.PlatformSettings.Macos.MacosVersion)),
				}
			}
		}
	}

	// The queue exists from here on, so every path out has to record it or Terraform is left with an
	// orphan that only terraform import recovers. Deferred so a new early return cannot forget it,
	// and so the diagnostics from the write are not dropped as the two error paths below dropped
	// them. State alongside an error taints the instance, which is the better trade here: the queue
	// really was created, and a taint is cleared with terraform untaint.
	defer func() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}()

	// GraphQL API does not allow Cluster Queue to be created with Dispatch Paused
	// so Pause Dispatch after creation if required. This goes before the affinity update, as the pause
	// does in Update, so that a failure there leaves the queue paused rather than dispatching jobs.
	if plan.DispatchPaused.ValueBool() {
		log.Printf("Pausing dispatch on cluster queue with key %s", plan.Key.ValueString())
		pauseCtx, cancel := mutationContext(ctx, timeout)
		defer cancel()

		err = cq.pauseDispatch(pauseCtx, state, &resp.Diagnostics)
		if err != nil {
			return
		}
		state.DispatchPaused = types.BoolValue(true)
	}

	desiredAffinity := RetryAgentAffinityPreferWarmest
	if !plan.RetryAgentAffinity.IsNull() && !plan.RetryAgentAffinity.IsUnknown() {
		desiredAffinity = plan.RetryAgentAffinity.ValueString()
	}

	if desiredAffinity != RetryAgentAffinityPreferWarmest {
		affinityCtx, cancel := mutationContext(ctx, timeout)
		defer cancel()

		err := cq.updateClusterQueueViaREST(affinityCtx, state.ClusterUuid.ValueString(), state.Uuid.ValueString(), desiredAffinity)
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to set retry_agent_affinity",
				fmt.Sprintf("Queue %s created but retry_agent_affinity could not be set: %s", state.Key.ValueString(), err.Error()),
			)
			return
		}
		state.RetryAgentAffinity = types.StringValue(desiredAffinity)
	}
}

func (cq *clusterQueueResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state clusterQueueResourceModel

	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, readDiags := cq.client.readTimeout(ctx)
	resp.Diagnostics.Append(readDiags...)

	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	log.Printf("Getting cluster queue with ID %s using Node interface...", state.Id.ValueString())
	r, err := getClusterQueueByNode(requestCtx, cq.client.genqlient, state.Id.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to read Cluster Queue",
			fmt.Sprintf("Unable to read Cluster Queue: %s", err.Error()),
		)
		return
	}

	// Check if the node exists and is a ClusterQueue
	if r.Node == nil {
		resp.Diagnostics.AddWarning(
			"Cluster Queue not found",
			"Removing Cluster Queue from state...",
		)
		resp.State.RemoveResource(ctx)
		return
	}

	clusterQueue, ok := r.Node.(*getClusterQueueByNodeNodeClusterQueue)
	if !ok {
		resp.Diagnostics.AddError(
			"Invalid node type",
			"The returned node is not a ClusterQueue",
		)
		return
	}

	log.Printf("Found cluster queue with ID %s", clusterQueue.Id)
	updateClusterQueueResourceFromNode(*clusterQueue, &state)

	restResponse, err := cq.getClusterQueueViaREST(requestCtx, state.ClusterUuid.ValueString(), state.Uuid.ValueString())
	if err != nil {
		// This used to record the schema default here, which is the one value a failed read must not
		// write: a queue configured prefer-warmest that Buildkite has set to prefer-different then
		// matches its own configuration, so no plan ever shows the drift and the queue stays wrong.
		if !isAPIStatus(err, http.StatusForbidden) {
			resp.Diagnostics.AddError(
				"Unable to read retry_agent_affinity",
				fmt.Sprintf("Queue %s read successfully but retry_agent_affinity is unavailable: %s", state.Key.ValueString(), err.Error()),
			)
			return
		}
		// An import, or state written before this attribute existed, has no last known value to keep.
		// Recording the default there is the same fabrication, and leaving it null plans the default
		// against a null prior and then fails the apply on this very refusal, so say so instead.
		if state.RetryAgentAffinity.IsNull() {
			resp.Diagnostics.AddError(
				"Unable to read retry_agent_affinity",
				fmt.Sprintf("Queue %s was read, but retry_agent_affinity was refused and state holds no previous value to keep. The API token needs the read_clusters scope: %s", state.Key.ValueString(), err.Error()),
			)
			return
		}
		// tolerate a token that reads the queue over GraphQL but not over REST, as the organization
		// resource does for its api-settings, and keep the last known value rather than inventing one
		resp.Diagnostics.AddWarning(
			"Unable to read retry_agent_affinity",
			fmt.Sprintf("Queue %s read successfully but retry_agent_affinity is unavailable, keeping the last known value: %s", state.Key.ValueString(), err.Error()),
		)
	} else {
		state.RetryAgentAffinity = types.StringValue(restResponse.RetryAgentAffinity)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (cq *clusterQueueResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// <cluster uuid>/<queue key> is also accepted and resolved to the GraphQL ID
	if cluster, key, ok := parseClusterQueueImportID(req.ID); ok {
		timeout, diags := cq.client.readTimeout(ctx)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}

		// Import has no timeout of its own, so the lookup, which pages through the cluster's
		// queues, gets the read timeout as one budget.
		requestCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		id, err := cq.findClusterQueueID(requestCtx, cluster, key)
		if err != nil {
			resp.Diagnostics.AddError("Unable to import cluster queue", fmt.Sprintf("Could not find queue %q in cluster %q: %s", key, cluster, err.Error()))
			return
		}
		req.ID = fmt.Sprintf("%s,%s", id, cluster)
	}

	importComponents := strings.Split(req.ID, ",")

	if len(importComponents) != 2 || importComponents[0] == "" || importComponents[1] == "" {
		resp.Diagnostics.AddError(
			"Unexpected Import Identifier",
			fmt.Sprintf("Expected import identifier with format: id,cluster_uuid or cluster_uuid/key. Got: %q", req.ID),
		)
		return
	}

	// Adding the cluster queue ID/cluster UUID to state for Read
	log.Printf("Importing cluster queue %s ...", importComponents[0])
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), importComponents[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cluster_uuid"), importComponents[1])...)
}

// findClusterQueueID pages through the cluster's queues for the one with the given key
func (cq *clusterQueueResource) findClusterQueueID(ctx context.Context, clusterUuid, key string) (string, error) {
	var cursor *string
	for {
		r, err := getClusterQueues(ctx, cq.client.genqlient, cq.client.organization, clusterUuid, cursor)
		if err != nil {
			return "", err
		}
		for _, edge := range r.Organization.Cluster.Queues.Edges {
			if edge.Node.Key == key {
				return edge.Node.Id, nil
			}
		}
		if !r.Organization.Cluster.Queues.PageInfo.HasNextPage {
			return "", fmt.Errorf("no such cluster, or no queue with that key in it")
		}
		cursor = &r.Organization.Cluster.Queues.PageInfo.EndCursor
	}
}

func (cq *clusterQueueResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state clusterQueueResourceModel
	var planDispatchPaused, stateDispatchPaused bool

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := cq.client.updateTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	var r *updateClusterQueueResponse
	hosted := (*HostedAgentsQueueSettingsUpdateInput)(nil)
	if state.HostedAgents != nil {
		hosted = &HostedAgentsQueueSettingsUpdateInput{
			InstanceShape: HostedAgentInstanceShapeName(plan.HostedAgents.InstanceShape.ValueString()),
		}

		// Set Hosted Agents input fields to nil to account for when
		// hosted_agents.linux or hosted_agents.mac attributes are removed
		// and a null can be sent in the clusterQueueUpdate mutation API call
		if state.HostedAgents.Linux != nil {
			hosted.PlatformSettings = HostedAgentsPlatformSettingsInput{
				Linux: &HostedAgentsLinuxPlatformSettingsInput{
					AgentImageRef: nil,
				},
			}
		} else if state.HostedAgents.Mac != nil {
			hosted.PlatformSettings = HostedAgentsPlatformSettingsInput{
				Macos: &HostedAgentsMacosPlatformSettingsInput{
					XcodeVersion: nil,
				},
			}
		}

		if plan.HostedAgents.Linux != nil {
			hosted.PlatformSettings.Linux = &HostedAgentsLinuxPlatformSettingsInput{
				AgentImageRef: plan.HostedAgents.Linux.ImageAgentRef.ValueStringPointer(),
			}
		} else if plan.HostedAgents.Mac != nil {
			hosted.PlatformSettings.Macos = &HostedAgentsMacosPlatformSettingsInput{
				XcodeVersion: plan.HostedAgents.Mac.XcodeVersion.ValueStringPointer(),
			}

			if !plan.HostedAgents.Mac.MacosVersion.IsNull() && !plan.HostedAgents.Mac.MacosVersion.IsUnknown() {
				version := HostedAgentMacOSVersion(plan.HostedAgents.Mac.MacosVersion.ValueString())
				hosted.PlatformSettings.Macos.MacosVersion = &version
			}
		}
	}

	// A lookup changes nothing, so it takes the plain timeout rather than mutationContext.
	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	org, err := cq.client.GetOrganizationID(lookupCtx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to get organization ID", fmt.Sprintf("Failed to get organization ID: %s", err.Error()))
		return
	}

	log.Printf("Updating cluster queue %s ...", state.Id.ValueString())

	// Extract the planned and state values for DispatchPaused attribute
	// to compare if the Queue should be paused or resumed
	// if neither do nothing
	planDispatchPaused = plan.DispatchPaused.ValueBool()
	stateDispatchPaused = state.DispatchPaused.ValueBool()

	// Pausing or resuming dispatch is a mutation in its own right, and the steps around it can still
	// fail after it has applied. Persist on the way out either way, deferred so a new early return
	// cannot forget it, and record the change as soon as it applies rather than waiting for a later
	// response to confirm it.
	defer func() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}()

	// The pause goes before the rest of the update and the resume goes after it, so that a failure
	// part way through leaves the queue paused rather than dispatching jobs against a configuration
	// that only half applied. Paused is the safe state to fail into, and it is the state a
	// practitioner asked for in one direction and has not finished leaving in the other.
	if planDispatchPaused && !stateDispatchPaused {
		pauseCtx, cancel := mutationContext(ctx, timeout)
		defer cancel()

		if err := cq.pauseDispatch(pauseCtx, state, &resp.Diagnostics); err != nil {
			// Error added to diagnostics within pauseDispatch
			return
		}
		state.DispatchPaused = types.BoolValue(true)
	}

	// Only sent when it changes, so an unrelated update never touches it
	var useGithubAppToken *bool
	if !plan.UseGithubAppToken.IsUnknown() && !plan.UseGithubAppToken.Equal(state.UseGithubAppToken) {
		useGithubAppToken = plan.UseGithubAppToken.ValueBoolPointer()
	}

	updateCtx, cancel := mutationContext(ctx, timeout)
	defer cancel()

	r, err = updateClusterQueue(updateCtx,
		cq.client.genqlient,
		*org,
		state.Id.ValueString(),
		plan.Description.ValueStringPointer(),
		hosted,
		useGithubAppToken,
	)
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to update Cluster Queue",
			fmt.Sprintf("Unable to update Cluster Queue: %s", err.Error()),
		)
		return
	}

	// Everything the mutation applied, recorded together and before the REST call below, which can
	// fail after the new instance shape is already live on the queue.
	state.Description = types.StringPointerValue(r.ClusterQueueUpdate.ClusterQueue.Description)
	state.DispatchPaused = types.BoolValue(r.ClusterQueueUpdate.ClusterQueue.DispatchPaused)
	state.UseGithubAppToken = types.BoolValue(r.ClusterQueueUpdate.ClusterQueue.UseGithubAppToken)

	if state.HostedAgents != nil {
		state.HostedAgents = &hostedAgentResourceModel{
			InstanceShape: types.StringValue(string(r.ClusterQueueUpdate.ClusterQueue.HostedAgents.InstanceShape.Name)),
		}
		if plan.HostedAgents.Mac != nil {
			var version types.String

			if r.ClusterQueueUpdate.ClusterQueue.HostedAgents.PlatformSettings.Macos.MacosVersion != nil {
				version = types.StringValue(string(*r.ClusterQueueUpdate.ClusterQueue.HostedAgents.PlatformSettings.Macos.MacosVersion))
			}

			state.HostedAgents.Mac = &macConfigModel{
				XcodeVersion: types.StringValue(r.ClusterQueueUpdate.ClusterQueue.HostedAgents.PlatformSettings.Macos.XcodeVersion),
				MacosVersion: version,
			}
		}
		if plan.HostedAgents.Linux != nil {
			state.HostedAgents.Linux = &linuxConfigModel{
				ImageAgentRef: types.StringValue(r.ClusterQueueUpdate.ClusterQueue.HostedAgents.PlatformSettings.Linux.AgentImageRef),
			}
		}
	}

	if !plan.RetryAgentAffinity.Equal(state.RetryAgentAffinity) {
		desiredAffinity := plan.RetryAgentAffinity.ValueString()
		affinityCtx, cancel := mutationContext(ctx, timeout)
		defer cancel()

		err := cq.updateClusterQueueViaREST(affinityCtx, state.ClusterUuid.ValueString(), state.Uuid.ValueString(), desiredAffinity)
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to update retry_agent_affinity",
				fmt.Sprintf("Unable to update retry_agent_affinity for queue %s: %s", state.Key.ValueString(), err.Error()),
			)
			return
		}
		state.RetryAgentAffinity = types.StringValue(desiredAffinity)
	}

	// Last, per the ordering note above: everything the plan asked for has applied, so there is
	// nothing left that a resumed queue could pick up jobs against.
	if !planDispatchPaused && stateDispatchPaused {
		resumeCtx, cancel := mutationContext(ctx, timeout)
		defer cancel()

		if err := cq.resumeDispatch(resumeCtx, state, &resp.Diagnostics); err != nil {
			// Error added to diagnostics within resumeDispatch
			return
		}
		state.DispatchPaused = types.BoolValue(false)
	}
}

func (cq *clusterQueueResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var plan clusterQueueResourceModel

	diags := req.State.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, deleteDiags := cq.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(deleteDiags...)

	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := mutationContext(ctx, timeout)
	defer cancel()

	org, err := cq.client.GetOrganizationID(requestCtx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to get organization ID", fmt.Sprintf("Failed to get organization ID: %s", err.Error()))
		return
	}

	log.Printf("Deleting cluster queue %s ...", plan.Id.ValueString())
	_, err = deleteClusterQueue(requestCtx,
		cq.client.genqlient,
		*org,
		plan.Id.ValueString(),
	)
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to delete Cluster Queue",
			fmt.Sprintf("Unable to delete Cluster Queue: %s", err.Error()),
		)
		return
	}
}

type hostedAgentValidator struct{}

func (v hostedAgentValidator) Description(ctx context.Context) string {
	return "validates platform and instance shape compatibility"
}

func (v hostedAgentValidator) MarkdownDescription(ctx context.Context) string {
	return "Validates that the instance shape is compatible with the selected platform"
}

func (v hostedAgentValidator) ValidateObject(ctx context.Context, req validator.ObjectRequest, resp *validator.ObjectResponse) {
	// Skip validation if config is null
	if req.ConfigValue.IsNull() {
		return
	}

	var data struct {
		Mac           types.Object `tfsdk:"mac"`
		Linux         types.Object `tfsdk:"linux"`
		InstanceShape types.String `tfsdk:"instance_shape"`
	}

	diags := req.ConfigValue.As(ctx, &data, basetypes.ObjectAsOptions{})
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	// Skip if no instance shape is specified
	if data.InstanceShape.IsNull() || data.InstanceShape.IsUnknown() {
		return
	}

	shape := data.InstanceShape.ValueString()
	hasMac := !data.Mac.IsNull() && !data.Mac.IsUnknown()
	hasLinux := !data.Linux.IsNull() && !data.Linux.IsUnknown()

	// Validate that only one platform is specified
	if hasMac && hasLinux {
		resp.Diagnostics.AddAttributeError(
			path.Root("hosted_agents"),
			"Invalid platform configuration",
			"Only one platform (mac or linux) can be specified at a time",
		)
		return
	}

	// Validate Mac shapes
	if hasMac {
		isValid := false
		for _, validShape := range MacInstanceShapes {
			if shape == validShape {
				isValid = true
				break
			}
		}
		if !isValid {
			resp.Diagnostics.AddAttributeError(
				path.Root("instance_shape"),
				"Invalid instance shape for Mac platform",
				fmt.Sprintf("Instance shape %s is not valid for Mac platform. Valid shapes are: %v", shape, MacInstanceShapes),
			)
		}
	}

	// Validate Linux shapes
	if hasLinux {
		isValid := false
		for _, validShape := range LinuxInstanceShapes {
			if shape == validShape {
				isValid = true
				break
			}
		}
		if !isValid {
			resp.Diagnostics.AddAttributeError(
				path.Root("instance_shape"),
				"Invalid instance shape for Linux platform",
				fmt.Sprintf("Instance shape %s is not valid for Linux platform. Valid shapes are: %v", shape, LinuxInstanceShapes),
			)
		}
	}
}

func updateClusterQueueResourceFromNode(clusterQueueNode getClusterQueueByNodeNodeClusterQueue, cq *clusterQueueResourceModel) {
	cq.Id = types.StringValue(clusterQueueNode.Id)
	cq.Uuid = types.StringValue(clusterQueueNode.Uuid)
	cq.Key = types.StringValue(clusterQueueNode.Key)
	cq.Description = types.StringPointerValue(clusterQueueNode.Description)
	cq.ClusterId = types.StringValue(clusterQueueNode.Cluster.Id)
	cq.ClusterUuid = types.StringValue(clusterQueueNode.Cluster.Uuid)
	cq.DispatchPaused = types.BoolValue(clusterQueueNode.DispatchPaused)
	cq.UseGithubAppToken = types.BoolValue(clusterQueueNode.UseGithubAppToken)

	if clusterQueueNode.Hosted {
		cq.HostedAgents = &hostedAgentResourceModel{
			InstanceShape: types.StringValue(string(clusterQueueNode.HostedAgents.InstanceShape.Name)),
		}
		if clusterQueueNode.HostedAgents.PlatformSettings.Linux.AgentImageRef != "" {
			cq.HostedAgents.Linux = &linuxConfigModel{
				ImageAgentRef: types.StringValue(clusterQueueNode.HostedAgents.PlatformSettings.Linux.AgentImageRef),
			}
		}
		if clusterQueueNode.HostedAgents.PlatformSettings.Macos.XcodeVersion != "" {
			if clusterQueueNode.HostedAgents.PlatformSettings.Macos.MacosVersion != nil {
				cq.HostedAgents.Mac = &macConfigModel{
					XcodeVersion: types.StringValue(clusterQueueNode.HostedAgents.PlatformSettings.Macos.XcodeVersion),
					MacosVersion: types.StringValue(string(*clusterQueueNode.HostedAgents.PlatformSettings.Macos.MacosVersion)),
				}
			} else {
				cq.HostedAgents.Mac = &macConfigModel{
					XcodeVersion: types.StringValue(clusterQueueNode.HostedAgents.PlatformSettings.Macos.XcodeVersion),
				}
			}
		}
	}
}

func (cq *clusterQueueResource) pauseDispatch(ctx context.Context, state clusterQueueResourceModel, diag *diag.Diagnostics) error {
	log.Printf("Pausing dispatch for cluster queue %s", state.Key.ValueString())
	_, err := pauseDispatchClusterQueue(ctx, cq.client.genqlient, state.Id.ValueString())
	if err != nil {
		diag.AddError(
			"Unable to pause Cluster Queue dispatch",
			fmt.Sprintf("Unable to pause dispatch for cluster queue: %s", err.Error()),
		)
	}

	return err
}

func (cq *clusterQueueResource) resumeDispatch(ctx context.Context, state clusterQueueResourceModel, diag *diag.Diagnostics) error {
	log.Printf("Resuming dispatch for cluster queue %s", state.Key.ValueString())
	_, err := resumeDispatchClusterQueue(ctx, cq.client.genqlient, state.Id.ValueString())
	if err != nil {
		diag.AddError(
			"Unable to resume Cluster Queue dispatch",
			fmt.Sprintf("Unable to resume dispatch for cluster queue: %s", err.Error()),
		)
	}

	return err
}

type clusterQueueRestResponse struct {
	RetryAgentAffinity string `json:"retry_agent_affinity"`
}

func (cq *clusterQueueResource) getClusterQueueViaREST(ctx context.Context, clusterUuid, queueUuid string) (*clusterQueueRestResponse, error) {
	if clusterUuid == "" || queueUuid == "" {
		return nil, fmt.Errorf("clusterUuid and queueUuid must not be empty")
	}
	path := fmt.Sprintf("/v2/organizations/%s/clusters/%s/queues/%s", cq.client.organization, clusterUuid, queueUuid)
	var response clusterQueueRestResponse
	err := cq.client.makeRequest(ctx, "GET", path, nil, &response)
	if err != nil {
		return nil, err
	}
	return &response, nil
}

func (cq *clusterQueueResource) updateClusterQueueViaREST(ctx context.Context, clusterUuid, queueUuid string, retryAgentAffinity string) error {
	if clusterUuid == "" || queueUuid == "" {
		return fmt.Errorf("clusterUuid and queueUuid must not be empty")
	}
	if retryAgentAffinity != RetryAgentAffinityPreferWarmest && retryAgentAffinity != RetryAgentAffinityPreferDifferent {
		return fmt.Errorf("invalid retry_agent_affinity value: %s", retryAgentAffinity)
	}
	path := fmt.Sprintf("/v2/organizations/%s/clusters/%s/queues/%s", cq.client.organization, clusterUuid, queueUuid)
	payload := map[string]interface{}{
		"retry_agent_affinity": retryAgentAffinity,
	}
	var response clusterQueueRestResponse
	return cq.client.makeRequest(ctx, http.MethodPatch, path, payload, &response)
}
