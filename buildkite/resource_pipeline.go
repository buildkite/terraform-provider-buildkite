package buildkite

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unsafe"

	"github.com/MakeNowJust/heredoc"
	custom_modifier "github.com/buildkite/terraform-provider-buildkite/internal/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
	"github.com/shurcooL/graphql"
)

const defaultSteps = `steps:
- label: ':pipeline: Pipeline Upload'
  command: buildkite-agent pipeline upload`

// PipelineNode represents a pipeline as returned from the GraphQL API
type Cluster struct {
	ID graphql.String
}
type Repository struct {
	URL graphql.String
}
type Steps struct {
	YAML graphql.String
}
type PipelineNode struct {
	AllowRebuilds                        graphql.Boolean
	BadgeUrl                             graphql.String `graphql:"badgeURL"`
	BranchConfiguration                  graphql.String
	CancelIntermediateBuilds             graphql.Boolean
	CancelIntermediateBuildsBranchFilter graphql.String
	Cluster                              Cluster
	DefaultBranch                        graphql.String
	DefaultTimeoutInMinutes              graphql.Int
	MaximumTimeoutInMinutes              graphql.Int
	Description                          graphql.String
	ID                                   graphql.String
	Name                                 graphql.String
	Repository                           Repository
	PipelineUuid                         graphql.String
	SkipIntermediateBuilds               graphql.Boolean
	SkipIntermediateBuildsBranchFilter   graphql.String
	Slug                                 graphql.String
	Steps                                Steps
	Tags                                 []PipelineTag
	WebhookURL                           graphql.String `graphql:"webhookURL"`
}

type PipelineTag struct {
	Label graphql.String
}

type pipelineResourceModel struct {
	AllowRebuilds                        types.Bool   `tfsdk:"allow_rebuilds"`
	Archived                             types.Bool   `tfsdk:"archived"`
	BadgeUrl                             types.String `tfsdk:"badge_url"`
	BranchConfiguration                  types.String `tfsdk:"branch_configuration"`
	CancelIntermediateBuilds             types.Bool   `tfsdk:"cancel_intermediate_builds"`
	CancelIntermediateBuildsBranchFilter types.String `tfsdk:"cancel_intermediate_builds_branch_filter"`
	CloneMirrorUrl                       types.String `tfsdk:"clone_mirror_url"`
	Color                                types.String `tfsdk:"color"`
	ClusterId                            types.String `tfsdk:"cluster_id"`
	ClusterName                          types.String `tfsdk:"cluster_name"`

	DefaultTeamId                      types.String           `tfsdk:"default_team_id"`
	DefaultBranch                      types.String           `tfsdk:"default_branch"`
	DefaultTimeoutInMinutes            types.Int64            `tfsdk:"default_timeout_in_minutes"`
	Description                        types.String           `tfsdk:"description"`
	Emoji                              types.String           `tfsdk:"emoji"`
	GithubWebhooksEnabled              types.Bool             `tfsdk:"github_webhooks_enabled"`
	Id                                 types.String           `tfsdk:"id"`
	MaximumTimeoutInMinutes            types.Int64            `tfsdk:"maximum_timeout_in_minutes"`
	Name                               types.String           `tfsdk:"name"`
	PipelineTemplateId                 types.String           `tfsdk:"pipeline_template_id"`
	ProviderSettings                   *providerSettingsModel `tfsdk:"provider_settings"`
	Repository                         types.String           `tfsdk:"repository"`
	SkipIntermediateBuilds             types.Bool             `tfsdk:"skip_intermediate_builds"`
	SkipIntermediateBuildsBranchFilter types.String           `tfsdk:"skip_intermediate_builds_branch_filter"`
	Slug                               types.String           `tfsdk:"slug"`
	Steps                              types.String           `tfsdk:"steps"`
	Tags                               []types.String         `tfsdk:"tags"`
	UUID                               types.String           `tfsdk:"uuid"`
	Visibility                         types.String           `tfsdk:"visibility"`
	WebhookUrl                         types.String           `tfsdk:"webhook_url"`
}

type providerSettingsModel struct {
	TriggerMode                             types.String `tfsdk:"trigger_mode"`
	BuildIssues                             types.Bool   `tfsdk:"build_issues"`
	BuildPullRequests                       types.Bool   `tfsdk:"build_pull_requests"`
	PullRequestBranchFilterEnabled          types.Bool   `tfsdk:"pull_request_branch_filter_enabled"`
	PullRequestBranchFilterConfiguration    types.String `tfsdk:"pull_request_branch_filter_configuration"`
	SkipBuildsForExistingCommits            types.Bool   `tfsdk:"skip_builds_for_existing_commits"`
	SkipPullRequestBuildsForExistingCommits types.Bool   `tfsdk:"skip_pull_request_builds_for_existing_commits"`
	BuildPullRequestReadyForReview          types.Bool   `tfsdk:"build_pull_request_ready_for_review"`
	BuildPullRequestMergeCommits            types.Bool   `tfsdk:"build_pull_request_merge_commits"`
	BuildPullRequestLabelsChanged           types.Bool   `tfsdk:"build_pull_request_labels_changed"`
	BuildPullRequestBaseBranchChanged       types.Bool   `tfsdk:"build_pull_request_base_branch_changed"`
	BuildPullRequestForks                   types.Bool   `tfsdk:"build_pull_request_forks"`
	PrefixPullRequestForkBranchNames        types.Bool   `tfsdk:"prefix_pull_request_fork_branch_names"`
	BuildBranches                           types.Bool   `tfsdk:"build_branches"`
	BuildTags                               types.Bool   `tfsdk:"build_tags"`
	CancelDeletedBranchBuilds               types.Bool   `tfsdk:"cancel_deleted_branch_builds"`
	FilterEnabled                           types.Bool   `tfsdk:"filter_enabled"`
	FilterCondition                         types.String `tfsdk:"filter_condition"`
	PublishCommitStatus                     types.Bool   `tfsdk:"publish_commit_status"`
	PublishBlockedAsPending                 types.Bool   `tfsdk:"publish_blocked_as_pending"`
	PublishCommitStatusPerStep              types.Bool   `tfsdk:"publish_commit_status_per_step"`
	UseStepKeyAsCommitStatus                types.Bool   `tfsdk:"use_step_key_as_commit_status"`
	SeparatePullRequestStatuses             types.Bool   `tfsdk:"separate_pull_request_statuses"`
	IgnoreDefaultBranchPullRequests         types.Bool   `tfsdk:"ignore_default_branch_pull_requests"`
	BuildMergeGroupChecksRequested          types.Bool   `tfsdk:"build_merge_group_checks_requested"`
	CancelWhenMergeGroupDestroyed           types.Bool   `tfsdk:"cancel_when_merge_group_destroyed"`
	UseMergeGroupBaseCommitForGitDiffBase   types.Bool   `tfsdk:"use_merge_group_base_commit_for_git_diff_base"`
	BuildIssueCommentCreated                types.Bool   `tfsdk:"build_issue_comment_created"`
	IssueCommentCommandWord                 types.String `tfsdk:"issue_comment_command_word"`
	IssueCommentMatchMode                   types.String `tfsdk:"issue_comment_match_mode"`
	BuildPullRequestReviewCommentCreated    types.Bool   `tfsdk:"build_pull_request_review_comment_created"`
	ReviewCommentCommandWord                types.String `tfsdk:"review_comment_command_word"`
	ReviewCommentMatchMode                  types.String `tfsdk:"review_comment_match_mode"`
	BuildPullRequestDequeued                types.Bool   `tfsdk:"build_pull_request_dequeued"`
	BuildPullRequestReopened                types.Bool   `tfsdk:"build_pull_request_reopened"`
	BuildPullRequestStacks                  types.Bool   `tfsdk:"build_pull_request_stacks"`
	GithubWorkflowAccessTokensEnabled       types.Bool   `tfsdk:"github_workflow_access_tokens_enabled"`
	SkipBuildsForClosedPullRequests         types.Bool   `tfsdk:"skip_builds_for_closed_pull_requests"`
	PreventCustomStatusesBuildkitePrefix    types.Bool   `tfsdk:"prevent_custom_statuses_from_using_buildkite_prefix"`
	BuildCheckRunCompleted                  types.Bool   `tfsdk:"build_check_run_completed"`
	BuildCreateEvent                        types.Bool   `tfsdk:"build_create_event"`
	BuildDeploymentStatusCreated            types.Bool   `tfsdk:"build_deployment_status_created"`
	BuildPullRequestConvertedToDraft        types.Bool   `tfsdk:"build_pull_request_converted_to_draft"`
	BuildPullRequestEdited                  types.Bool   `tfsdk:"build_pull_request_edited"`
	BuildPullRequestReviewRequested         types.Bool   `tfsdk:"build_pull_request_review_requested"`
	BuildPullRequestReviewDismissed         types.Bool   `tfsdk:"build_pull_request_review_dismissed"`
	BuildPullRequestReviewSubmitted         types.Bool   `tfsdk:"build_pull_request_review_submitted"`
	BuildReleaseCreated                     types.Bool   `tfsdk:"build_release_created"`
	BuildReleasePublished                   types.Bool   `tfsdk:"build_release_published"`
	BuildReleaseReleased                    types.Bool   `tfsdk:"build_release_released"`
}

type pipelineResource struct {
	client          *Client
	archiveOnDelete *bool
}

type pipelineResponse interface {
	GetId() string
	GetPipelineUuid() string
	GetAllowRebuilds() bool
	GetArchived() bool
	GetBadgeURL() string
	GetBranchConfiguration() *string
	GetCancelIntermediateBuilds() bool
	GetCancelIntermediateBuildsBranchFilter() string
	GetCloneMirrorUrl() *string
	GetCluster() PipelineFieldsCluster
	GetColor() *string
	GetDefaultBranch() string
	GetDefaultTimeoutInMinutes() *int
	GetMaximumTimeoutInMinutes() *int
	GetDescription() string
	GetEmoji() *string
	GetName() string
	GetRepository() PipelineFieldsRepository
	GetPipelineTemplate() PipelineFieldsPipelineTemplate
	GetSkipIntermediateBuilds() bool
	GetSkipIntermediateBuildsBranchFilter() string
	GetSlug() string
	GetSteps() PipelineFieldsStepsPipelineSteps
	GetTags() []PipelineFieldsTagsPipelineTag
	GetVisibility() PipelineVisibility
	GetWebhookURL() string
}

func newPipelineResource(archiveOnDelete *bool) func() resource.Resource {
	return func() resource.Resource {
		return &pipelineResource{
			archiveOnDelete: archiveOnDelete,
		}
	}
}

// validateFilterConditionWithTriggerMode checks if filter_condition or filter_enabled is set
// when trigger_mode is "none" and adds a warning if so
func validateFilterConditionWithTriggerMode(providerSettings *providerSettingsModel, diagnostics *diag.Diagnostics) {
	if providerSettings == nil {
		return
	}

	filterConditionSet := !providerSettings.FilterCondition.IsNull() && providerSettings.FilterCondition.ValueString() != ""
	filterEnabledSet := !providerSettings.FilterEnabled.IsNull() && providerSettings.FilterEnabled.ValueBool()

	if filterConditionSet || filterEnabledSet {
		if providerSettings.TriggerMode.IsNull() || providerSettings.TriggerMode.ValueString() == "none" {
			diagnostics.AddWarning(
				"`filter_condition` requires `trigger_mode` to be `code`",
				"The `filter_condition` and `filter_enabled` attributes are only applicable when `trigger_mode` is set to `code`. They will be ignored when `trigger_mode` is `none` or not configured.",
			)
		}
	}
}

func (p *pipelineResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	p.client = req.ProviderData.(*Client)
}

func (p *pipelineResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, state pipelineResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	validateFilterConditionWithTriggerMode(plan.ProviderSettings, &resp.Diagnostics)

	// use the unsafe module to convert to an int. this is fine because the absolute max accepted by the API is much
	// less than an int
	defaultTimeoutInMinutes := (*int)(unsafe.Pointer(plan.DefaultTimeoutInMinutes.ValueInt64Pointer()))
	maxTimeoutInMinutes := (*int)(unsafe.Pointer(plan.MaximumTimeoutInMinutes.ValueInt64Pointer()))

	timeouts, diags := p.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	var response *createPipelineResponse
	log.Printf("Creating pipeline %s ...", plan.Name.ValueString())
	err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		org, err := p.client.GetOrganizationID(ctx)
		if err == nil {
			input := PipelineCreateInput{
				AllowRebuilds:                        plan.AllowRebuilds.ValueBool(),
				BranchConfiguration:                  plan.BranchConfiguration.ValueStringPointer(),
				CancelIntermediateBuilds:             plan.CancelIntermediateBuilds.ValueBool(),
				CancelIntermediateBuildsBranchFilter: plan.CancelIntermediateBuildsBranchFilter.ValueString(),
				CloneMirrorUrl:                       plan.CloneMirrorUrl.ValueStringPointer(),
				ClusterId:                            plan.ClusterId.ValueStringPointer(),
				Color:                                plan.Color.ValueStringPointer(),
				DefaultBranch:                        plan.DefaultBranch.ValueString(),
				DefaultTimeoutInMinutes:              defaultTimeoutInMinutes,
				Emoji:                                plan.Emoji.ValueStringPointer(),
				MaximumTimeoutInMinutes:              maxTimeoutInMinutes,
				Description:                          plan.Description.ValueString(),
				Name:                                 plan.Name.ValueString(),
				OrganizationId:                       *org,
				PipelineTemplateId:                   plan.PipelineTemplateId.ValueString(),
				Repository:                           PipelineRepositoryInput{Url: plan.Repository.ValueString()},
				SkipIntermediateBuilds:               plan.SkipIntermediateBuilds.ValueBool(),
				SkipIntermediateBuildsBranchFilter:   plan.SkipIntermediateBuildsBranchFilter.ValueString(),
				Steps:                                PipelineStepsInput{Yaml: plan.Steps.ValueString()},
				Tags:                                 getTagsFromSchema(&plan),
			}

			if !plan.Visibility.IsNull() {
				visibility := PipelineVisibility(plan.Visibility.ValueString())
				input.Visibility = visibility
			}

			// if a team has been specified, add that to the graphql payload
			if !plan.DefaultTeamId.IsNull() {
				input.Teams = []PipelineTeamAssignmentInput{
					{
						Id:          plan.DefaultTeamId.ValueString(),
						AccessLevel: PipelineAccessLevelsManageBuildAndRead,
					},
				}
			}

			response, err = createPipeline(ctx, p.client.genqlient, input)
		}
		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Failed to create pipeline",
			fmt.Sprintf("Failed to create pipeline: %s", err.Error()),
		)
		return
	}
	log.Printf("Successfully created pipeline with id '%s'.", response.PipelineCreate.Pipeline.Id)

	// Seed emoji from the plan first, so setPipelineModel keeps a "" that the API reads back as null
	state.Emoji = plan.Emoji
	setPipelineModel(&state, &response.PipelineCreate.Pipeline)
	state.DefaultTeamId = plan.DefaultTeamId

	useSlugValue := response.PipelineCreate.Pipeline.Slug

	// The pipeline exists from here on, so every path out has to record it. Returning without
	// setting state would leave it running in Buildkite with nothing in state pointing at it, and
	// the next apply would try to create it again. Terraform taints an instance whose Create
	// returned both state and an error, so the pipeline is replaced rather than patched up on the
	// next apply, but that is recoverable with terraform untaint and an orphan is not.
	defer func() {
		state.Slug = types.StringValue(useSlugValue)
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}()

	if len(plan.Slug.ValueString()) > 0 {
		pipelineExtraInfo, err := updatePipelineSlug(ctx, response.PipelineCreate.Pipeline.Slug, plan.Slug.ValueString(), "", p.client, timeouts)
		if err != nil {
			resp.Diagnostics.AddError("Unable to set pipeline slug from REST", err.Error())
			return
		}
		useSlugValue = plan.Slug.ValueString()

		updatePipelineResourceExtraInfo(&state, &pipelineExtraInfo)
	}

	if plan.ProviderSettings != nil {
		pipelineExtraInfo, err := updatePipelineExtraInfo(ctx, useSlugValue, plan.ProviderSettings, p.client, timeouts)
		if err != nil {
			resp.Diagnostics.AddError("Unable to set pipeline info from REST", err.Error())
			return
		}

		updatePipelineResourceExtraInfo(&state, &pipelineExtraInfo)
	} else {
		// no provider_settings provided
		state.ProviderSettings = plan.ProviderSettings
	}

	if !plan.GithubWebhooksEnabled.IsNull() && !plan.GithubWebhooksEnabled.IsUnknown() {
		enabled, err := getPipelineGithubWebhooks(ctx, useSlugValue, p.client, timeouts)
		if err != nil {
			resp.Diagnostics.AddError("Unable to read pipeline GitHub webhooks", err.Error())
			return
		}
		// new pipelines have webhooks enabled, so only call the API on a change
		if enabled != plan.GithubWebhooksEnabled.ValueBool() {
			if err := setPipelineGithubWebhooks(ctx, useSlugValue, plan.GithubWebhooksEnabled.ValueBool(), p.client, timeouts); err != nil {
				resp.Diagnostics.AddError("Unable to set pipeline GitHub webhooks", err.Error())
				return
			}
		}
	}
	state.GithubWebhooksEnabled = plan.GithubWebhooksEnabled

	// Archive last: the REST API rejects updates to archived pipelines, so all REST
	// calls (slug, provider settings) must complete before the pipeline is archived.
	if plan.Archived.ValueBool() {
		err = retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
			_, archiveErr := archivePipeline(ctx, p.client.genqlient, state.Id.ValueString())
			return retryContextError(archiveErr)
		})
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to archive pipeline",
				fmt.Sprintf("Unable to archive pipeline: %s", err.Error()),
			)
			return
		}
		state.Archived = types.BoolValue(true)
	}
}

func (p *pipelineResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state pipelineResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := p.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	if *p.archiveOnDelete {
		log.Printf("Pipeline %s set to archive on delete. Archiving...", state.Name.ValueString())

		err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
			_, err := archivePipeline(ctx, p.client.genqlient, state.Id.ValueString())
			return retryContextError(err)
		})
		if err != nil {
			resp.Diagnostics.AddError(
				"Could not archive pipeline",
				fmt.Sprintf("Could not archive pipeline %s", err.Error()),
			)
		}
		return
	}

	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		log.Printf("Deleting pipeline %s ...", state.Name.ValueString())
		_, err := deletePipeline(ctx, p.client.genqlient, state.Id.ValueString())

		if err != nil && isResourceNotFoundError(err) {
			return nil
		}

		if err != nil && isActiveJobsError(err) {
			log.Printf("Pipeline %s has active jobs, retrying deletion...", state.Name.ValueString())
			return retry.RetryableError(err)
		}

		return retryContextError(err)
	})
	if err != nil {
		errorMsg := fmt.Sprintf("Could not delete pipeline: %s", err.Error())
		if isActiveJobsError(err) {
			errorMsg = fmt.Sprintf("Could not delete pipeline %s due to active jobs/builds: %s. Please wait for jobs to complete or cancel them manually before retrying.",
				state.Name.ValueString(), err.Error())
		}
		resp.Diagnostics.AddError("Could not delete pipeline", errorMsg)
	}
}

func (*pipelineResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pipeline"
}

func (p *pipelineResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state pipelineResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := p.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()

	var response *getNodeResponse
	err := retryRead(requestCtx, func() error {
		var err error
		response, err = getNode(requestCtx, p.client.genqlient, state.Id.ValueString())
		return err
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to read pipeline",
			fmt.Sprintf("Unable to read pipeline: %s", err.Error()),
		)
		return
	}

	if pipelineNode, ok := response.Node.(*getNodeNodePipeline); ok {
		// no pipeline with given ID found, set empty state
		if pipelineNode == nil {
			resp.Diagnostics.AddError("Unable to get pipeline", fmt.Sprintf("Unable to get pipeline with ID %s (%v)", state.Id.ValueString(), err))
			return
		}

		setPipelineModel(&state, pipelineNode)

		// Refresh provider_settings only when the user configured it, via a dedicated GraphQL query
		// (kept out of the shared PipelineFields fragment so unrelated reads aren't coupled to the
		// provider settings subtree). Errors are surfaced, never swallowed, to avoid persisting stale
		// state.
		//
		// The state-based check above can't see a value that hasn't been imported into state yet, so
		// also check the marker ImportState sets on the read that immediately follows an import - this
		// makes sure a freshly imported pipeline's provider_settings gets fetched at least once.
		importPending, diags := req.Private.GetKey(ctx, "importRefreshProviderSettings")
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}

		if state.ProviderSettings != nil || len(importPending) > 0 {
			var providerSettingsResponse *getPipelineProviderSettingsResponse
			err := retry.RetryContext(requestCtx, timeouts, func() *retry.RetryError {
				var err error
				providerSettingsResponse, err = getPipelineProviderSettings(requestCtx, p.client.genqlient, state.Id.ValueString())
				return retryContextError(err)
			})
			if err != nil {
				resp.Diagnostics.AddError("Unable to read pipeline provider settings", err.Error())
				return
			}

			if psPipeline, ok := providerSettingsResponse.Node.(*getPipelineProviderSettingsNodePipeline); ok && psPipeline != nil {
				if mapped := mapProviderSettingsFromGraphQL(psPipeline.Repository.RepositoryProviderSettingsFields); mapped != nil {
					state.ProviderSettings = mapped
				}
			}

			if len(importPending) > 0 {
				resp.Diagnostics.Append(resp.Private.SetKey(ctx, "importRefreshProviderSettings", nil)...)
			}
		}

		// github_webhooks_enabled is only refreshed when it is managed
		if !state.GithubWebhooksEnabled.IsNull() {
			enabled, err := getPipelineGithubWebhooks(requestCtx, state.Slug.ValueString(), p.client, timeouts)
			if err != nil {
				resp.Diagnostics.AddError("Unable to read pipeline GitHub webhooks", err.Error())
				return
			}
			state.GithubWebhooksEnabled = types.BoolValue(enabled)
		}

		// pipeline default team is a terraform concept only so it takes some coercing
		teamResult, err := p.setDefaultTeamIfExists(requestCtx, &state, &pipelineNode.Teams.PipelineTeam)
		if err != nil {
			resp.Diagnostics.AddError("Error with default team configuration", err.Error())
			return
		}

		// Add warning if team was added back to enforce Terraform configuration
		if teamResult != nil && teamResult.teamAddedBack {
			resp.Diagnostics.AddWarning(
				"Default team missing from pipeline",
				fmt.Sprintf("The default team (ID: %s) is missing from the pipeline but exists in your organization. The team has been removed from state - run 'terraform apply' to add it back with Full Access.",
					teamResult.originalTeamId),
			)
		}

		// Add warning if team permissions were reduced
		if teamResult != nil && teamResult.reducedPermission {
			resp.Diagnostics.AddWarning(
				"Default team permission level reduced",
				fmt.Sprintf("The default team (ID: %s) no longer has Full Access (current level: %s). This may cause issues with pipeline updates, team management, or build triggering. Consider updating the team's permissions in the Buildkite UI or using a different team with Full Access as the default.",
					teamResult.originalTeamId, teamResult.accessLevel),
			)
		}

		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	} else {
		// no pipeline was found so remove it from state
		resp.Diagnostics.AddWarning("Pipeline not found", "Removing pipeline from state")
		resp.State.RemoveResource(ctx)
	}
}

type teamResult struct {
	reducedPermission bool
	teamAddedBack     bool
	originalTeamId    string
	accessLevel       string
}

// setDefaultTeamIfExists enforces the terraform configuration as the source of truth for team assignments
// - If no team is configured (null or unset), it does nothing, preserving user choice
// - If the configured team doesn't exist globally, it explicity fails
// - If the team exists but was removed from the pipeline, it sets state to null to trigger update
// - If the team exists on the pipeline but with reduced permissions, it warns but keeps the team
func (p *pipelineResource) setDefaultTeamIfExists(ctx context.Context, state *pipelineResourceModel, pipelineTeam *PipelineTeam) (*teamResult, error) {
	return p.setDefaultTeamIfExistsWithCandidate(ctx, state, pipelineTeam)
}

// setDefaultTeamIfExistsWithCandidate handles the logic for enforcing the Terraform configuration as source of truth
func (p *pipelineResource) setDefaultTeamIfExistsWithCandidate(ctx context.Context, state *pipelineResourceModel, pipelineTeam *PipelineTeam) (*teamResult, error) {
	result := &teamResult{}

	// Only enforce team validation if the user has explicitly configured a team ID
	// This preserves cases where users have set default_team_id = null or haven't set it at all
	if !state.DefaultTeamId.IsNull() {
		result.originalTeamId = state.DefaultTeamId.ValueString()

		// First, check if the team exists globally using getNode
		teamResponse, err := getNode(ctx, p.client.genqlient, result.originalTeamId)
		if err != nil {
			return nil, fmt.Errorf("failed to check if team exists: %w", err)
		}

		// If the team doesn't exist globally, fail the operation
		if teamResponse.Node == nil {
			return nil, fmt.Errorf("team with ID %s does not exist in the organization", result.originalTeamId)
		}

		// Check if it's actually a team node
		if _, ok := teamResponse.Node.(*getNodeNodeTeam); !ok {
			return nil, fmt.Errorf("ID %s does not refer to a team", result.originalTeamId)
		}

		// Check if the team is attached to the pipeline
		var foundAccessLevel *PipelineAccessLevels

		// Loop over all attached teams to find the current default team
		for _, team := range pipelineTeam.Edges {
			if state.DefaultTeamId.ValueString() == team.Node.Team.Id {
				foundAccessLevel = &team.Node.AccessLevel
				break
			}
		}

		// If there are multiple pages of teams, keep checking until we find the team or exhaust all pages
		if foundAccessLevel == nil && pipelineTeam.PageInfo.HasNextPage {
			slug := fmt.Sprintf("%s/%s", p.client.organization, state.Slug.ValueString())
			resp, err := getPipelineTeams(ctx, p.client.genqlient, slug, pipelineTeam.PageInfo.EndCursor)
			if err != nil {
				return nil, err
			}
			pt := resp.Pipeline.Teams.PipelineTeam
			return p.setDefaultTeamIfExistsWithCandidate(ctx, state, &pt)
		}

		// Handle the different scenarios based on what we found
		if foundAccessLevel == nil {
			// Team exists globally but is not attached to the pipeline, mark state as requiring drift correction
			state.DefaultTeamId = types.StringNull()
			result.teamAddedBack = true
		} else if *foundAccessLevel != PipelineAccessLevelsManageBuildAndRead {
			// The team exists on the pipeline but no longer has Full Access, so we will warn the user and respect the UI configuration
			result.reducedPermission = true
			result.accessLevel = string(*foundAccessLevel)
		}
		// No changes needed
	}

	return result, nil
}

func (*pipelineResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Version: 1,
		MarkdownDescription: heredoc.Doc(`
			This resource allows you to create and manage pipelines for repositories.

			More information on pipelines can be found in the [documentation](https://buildkite.com/docs/pipelines).

			-> **Note:** When creating a new pipeline, the Buildkite API requires at least one team to be associated with it. You must use the 'default_team_id' attribute to specify this initial team. The 'buildkite_pipeline_team' resource can then be used to manage team access for existing pipelines.

			-> **Note:** After importing a pipeline, 'color' and 'emoji' values left out of the configuration are cleared on the next apply.
		`),
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The GraphQL ID of the pipeline.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"allow_rebuilds": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Whether rebuilds are allowed for this pipeline.",
			},
			"archived": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Whether to archive this pipeline. Archived pipelines are hidden from most views and cannot run new builds.",
			},
			"branch_configuration": schema.StringAttribute{
				MarkdownDescription: "Configure the pipeline to only build on this branch conditional.",
				Optional:            true,
				Validators: []validator.String{
					branchFilterValidator{},
				},
			},
			"cancel_intermediate_builds": schema.BoolAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "Whether to cancel builds when a new commit is pushed to a matching branch.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"cancel_intermediate_builds_branch_filter": schema.StringAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "Filter the `cancel_intermediate_builds` setting based on this branch condition.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					branchFilterValidator{},
				},
			},
			"clone_mirror_url": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The optional repository URL agents use as a Git clone mirror. Requires the pipeline clone mirror feature to be enabled for the organization.",
			},
			"color": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "A color hex code to represent this pipeline.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(
						regexp.MustCompile(`^\#[a-zA-Z0-9]{6}$`),
						"must be a valid color hex code (#000000)",
					),
				},
			},
			"cluster_id": schema.StringAttribute{
				MarkdownDescription: "Attach this pipeline to the given cluster GraphQL ID.",
				Optional:            true,
			},
			"cluster_name": schema.StringAttribute{
				MarkdownDescription: "The name of the cluster the pipeline is (optionally) attached to.",
				Computed:            true,
			},
			"default_team_id": schema.StringAttribute{
				MarkdownDescription: "The GraphQL ID of a team to initially assign to the pipeline. This is required by the Buildkite API when creating a new pipeline. The team assigned here will be given 'Manage Build and Read' access. Further team associations can be managed with the `buildkite_pipeline_team` resource after the pipeline is created.",
				Optional:            true,
			},
			"default_branch": schema.StringAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "Default branch of the pipeline.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"default_timeout_in_minutes": schema.Int64Attribute{
				Computed:            true,
				Optional:            true,
				Default:             nil,
				MarkdownDescription: "Set pipeline wide timeout for command steps.",
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"emoji": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "An emoji that represents this pipeline.",
				Validators:          []validator.String{noSurroundingWhitespace()},
			},
			"github_webhooks_enabled": schema.BoolAttribute{
				Optional: true,
				MarkdownDescription: "Whether GitHub webhook processing is enabled for the pipeline. Only applies to GitHub and GitHub Enterprise repositories and requires the organization to be enrolled in the newer webhook triggers. " +
					"If omitted, the setting is left unchanged and is not read.",
			},
			"maximum_timeout_in_minutes": schema.Int64Attribute{
				Computed:            true,
				Optional:            true,
				Default:             nil,
				MarkdownDescription: "Set pipeline wide maximum timeout for command steps.",
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"description": schema.StringAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "Description for the pipeline. Can include emoji 🙌.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Name to give the pipeline.",
			},
			"pipeline_template_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The GraphQL ID of the pipeline template applied to this pipeline.",
			},
			"repository": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "URL to the repository this pipeline is configured for.",
			},
			"skip_intermediate_builds": schema.BoolAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "Whether to skip queued builds if a new commit is pushed to a matching branch.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"skip_intermediate_builds_branch_filter": schema.StringAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "Filter the `skip_intermediate_builds` setting based on this branch condition.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					branchFilterValidator{},
				},
			},
			"slug": schema.StringAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "A custom identifier for the pipeline. If provided, this slug will be used as the pipeline's URL path instead of automatically converting the pipeline name. If not provided, the slug will be [derived](https://buildkite.com/docs/apis/graphql/cookbooks/pipelines#create-a-pipeline-deriving-a-pipeline-slug-from-the-pipelines-name) from the pipeline `name`. Removing a custom slug from the configuration keeps it until the pipeline `name` changes.",
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 100),
					stringvalidator.RegexMatches(
						regexp.MustCompile(`^[a-z0-9\-]+$`),
						"can only contain lowercase characters, numbers and hyphens",
					),
				},
				PlanModifiers: []planmodifier.String{
					custom_modifier.UseDerivedPipelineSlug(),
				},
			},
			"steps": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "The YAML steps to configure for the pipeline. Can also accept the `steps` attribute from the [`buildkite_signed_pipeline_steps`](/docs/data-sources/signed_pipeline_steps) data source to enable a signed pipeline. Defaults to `buildkite-agent pipeline upload`.",
				Validators: []validator.String{
					stringvalidator.ConflictsWith(path.Expressions{
						path.MatchRoot("pipeline_template_id"),
					}...),
				},
			},
			"tags": schema.SetAttribute{
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				Default:             setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
				MarkdownDescription: "Tags to attribute to the pipeline. Useful for searching by in the UI.",
			},
			"uuid": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the pipeline.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"webhook_url": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The webhook URL used to trigger builds from VCS providers.",
				PlanModifiers: []planmodifier.String{
					// Keep the URL from state so an in-place update does not print it in the plan as changing.
					// It stays unknown when state holds "" (the refreshing token could not see it) or when the
					// repository changes: a Code Storage repository, for one, has no per-pipeline webhook URL.
					custom_modifier.UseNonEmptyStateIfUnchanged("repository"),
				},
			},
			"visibility": schema.StringAttribute{
				Computed:            true,
				Optional:            true,
				MarkdownDescription: "The visibility of the pipeline. Can be `PUBLIC` or `PRIVATE`. Only use `PUBLIC` visibility for pipelines without sensitive information. Defaults to `PRIVATE`.",
				Validators: []validator.String{
					stringvalidator.OneOf("PUBLIC", "PRIVATE"),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"badge_url": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The badge URL showing build state.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_settings": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Control settings depending on the VCS provider used in `repository`.",
				Attributes: map[string]schema.Attribute{
					"trigger_mode": schema.StringAttribute{
						Computed: true,
						Optional: true,
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseNonNullStateForUnknown(),
						},
						MarkdownDescription: heredoc.Docf(`
							What type of event to trigger builds on. Must be one of:
								- %s
								- %s
								- %s
								- %s

								-> %s is only valid if the pipeline uses a GitHub repository.
								-> If not set, the default value is %s and other provider settings defaults are applied.
						`,
							"`code` will create builds when code is pushed to GitHub.",
							"`deployment` will create builds when a deployment is created in GitHub.",
							"`fork` will create builds when the GitHub repository is forked.",
							"`none` will not create any builds based on GitHub activity.",
							"`trigger_mode`",
							"`code`",
						),
					},
					"build_pull_requests": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Whether to create builds for commits that are part of a pull request.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_issues": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Whether authenticated GitHub `issues` webhook deliveries create builds. Supported for GitHub.com pipelines only. Defaults to false.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"pull_request_branch_filter_enabled": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Filter pull request builds.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"pull_request_branch_filter_configuration": schema.StringAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Filter pull requests builds by the branch filter.",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseNonNullStateForUnknown(),
						},
						Validators: []validator.String{
							branchFilterValidator{},
						},
					},
					"skip_builds_for_existing_commits": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Whether to skip creating a new build if an existing build for the commit and branch already exists. This option is only valid if the pipeline uses a GitHub repository.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"skip_pull_request_builds_for_existing_commits": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Whether to skip creating a new build for a pull request if an existing build for the commit and branch already exists.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_ready_for_review": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a pull request changes to \"Ready for review\".",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_merge_commits": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to build the test merge commit (the merged result of a pull request with its base branch).",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_labels_changed": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds for pull requests when labels are added or removed.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_base_branch_changed": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds for pull requests when its base branch changes.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_forks": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds for pull requests from third-party forks.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"prefix_pull_request_fork_branch_names": schema.BoolAttribute{
						Computed: true,
						Optional: true,
						MarkdownDescription: "Prefix branch names for third-party fork builds to ensure they don't trigger branch conditions." +
							" For example, the main branch from some-user will become some-user:main.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_branches": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Whether to create builds when branches are pushed.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_tags": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds when tags are pushed.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"cancel_deleted_branch_builds": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Automatically cancel running builds for a branch if the branch is deleted.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"filter_enabled": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to filter builds to only run when the condition in `filter_condition` is true.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"filter_condition": schema.StringAttribute{
						Computed: true,
						Optional: true,
						MarkdownDescription: "The condition to evaluate when deciding if a build should run. This is only valid when `trigger_mode` is `code`. " +
							"More details available in [the documentation](https://buildkite.com/docs/pipelines/conditionals).",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseNonNullStateForUnknown(),
						},
						Validators: []validator.String{
							filterConditionValidator{},
						},
					},
					"publish_commit_status": schema.BoolAttribute{
						Optional:            true,
						Computed:            true,
						MarkdownDescription: "Whether to update the status of commits in Bitbucket, GitHub, or GitLab.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"publish_blocked_as_pending": schema.BoolAttribute{
						Computed: true,
						Optional: true,
						MarkdownDescription: "The status to use for blocked builds. Pending can be used with [required status checks](https://help.github.com/en/articles/enabling-required-status-checks)" +
							" to prevent merging pull requests with blocked builds.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"publish_commit_status_per_step": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a separate status for each job in a build, allowing you to see the status of each job directly in Bitbucket or GitHub.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"use_step_key_as_commit_status": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to use step keys as commit status names for per-step commit statuses. Requires `publish_commit_status` and `publish_commit_status_per_step` to also be enabled. Defaults to false.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"separate_pull_request_statuses": schema.BoolAttribute{
						Computed: true,
						Optional: true,
						MarkdownDescription: "Whether to create a separate status for pull request builds, allowing you to require a passing pull request" +
							" build in your [required status checks](https://help.github.com/en/articles/enabling-required-status-checks) in GitHub.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"ignore_default_branch_pull_requests": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to prevent caching pull requests with the source branch matching the default branch.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_merge_group_checks_requested": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create merge queue builds for a merge queue enabled GitHub repository with required status checks",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"cancel_when_merge_group_destroyed": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to cancel any running builds belonging to a removed merge group.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"use_merge_group_base_commit_for_git_diff_base": schema.BoolAttribute{
						Computed: true,
						Optional: true,
						MarkdownDescription: "When enabled, agents performing a git diff to determine steps to upload based on [`if_changed`](https://buildkite.com/docs/pipelines/configure/step-types/command-step#agent-applied-attributes)" +
							"comparisons will use the base commit that points to the previous merge group rather than the base branch",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_issue_comment_created": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds when an issue comment is created on a pull request.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"issue_comment_command_word": schema.StringAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "The command word used to trigger builds from pull request comments. Must be a single non-empty word with no whitespace, for example, \"/bk\". Multi-word commands such as \"/bk review\" are not supported. Matching follows `issue_comment_match_mode`. Defaults to \"/bk\".",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseNonNullStateForUnknown(),
						},
						Validators: []validator.String{
							stringvalidator.RegexMatches(regexp.MustCompile(`^[^\s\v\p{Z}\x{0085}\x00]+$`), "must be a single word with no whitespace or NUL characters and must not be empty"),
						},
					},
					"issue_comment_match_mode": schema.StringAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "How the issue comment command word is matched against the comment body. \"exact\" requires the entire whitespace-trimmed comment to equal the command word; \"contains\" matches if the command word appears anywhere in the comment. Both modes are case-insensitive. Defaults to \"exact\".",
						PlanModifiers: []planmodifier.String{
							// state written before "" was read as null must not be planned as ""
							custom_modifier.UseNonEmptyStateForUnknown(),
						},
						Validators: []validator.String{
							stringvalidator.OneOf("exact", "contains"),
						},
					},
					"build_pull_request_review_comment_created": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds when an inline review comment is created on a pull request. Requires `build_pull_requests` to be enabled.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"review_comment_command_word": schema.StringAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "The command word used to trigger builds from inline pull request review comments. Must be a single non-empty word with no whitespace, for example, \"/bk\". Multi-word commands such as \"/bk review\" are not supported. Matching follows `review_comment_match_mode`. Defaults to \"/bk\".",
						PlanModifiers: []planmodifier.String{
							stringplanmodifier.UseNonNullStateForUnknown(),
						},
						Validators: []validator.String{
							stringvalidator.RegexMatches(regexp.MustCompile(`^[^\s\v\p{Z}\x{0085}\x00]+$`), "must be a single word with no whitespace or NUL characters and must not be empty"),
						},
					},
					"review_comment_match_mode": schema.StringAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "How the review comment command word is matched against the comment body. \"exact\" requires the entire whitespace-trimmed comment to equal the command word; \"contains\" matches if the command word appears anywhere in the comment. Both modes are case-insensitive. Defaults to \"exact\".",
						PlanModifiers: []planmodifier.String{
							custom_modifier.UseNonEmptyStateForUnknown(),
						},
						Validators: []validator.String{
							stringvalidator.OneOf("exact", "contains"),
						},
					},
					"build_pull_request_dequeued": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds when a pull request is removed from a merge queue. Requires `build_pull_requests` to be enabled.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_reopened": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create builds when a pull request is reopened. Requires `build_pull_requests` to be enabled.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_stacks": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a pull request is added to a stack. Requires `build_pull_requests` to be enabled.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"github_workflow_access_tokens_enabled": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether jobs can request GitHub access tokens bounded by workflow permissions. GitHub only; the organization feature must also be enabled.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"skip_builds_for_closed_pull_requests": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to skip creating builds for a pull request once it is closed or merged, for example for late label changes from bots.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"prevent_custom_statuses_from_using_buildkite_prefix": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether custom commit statuses posted via `notify:` are prevented from using a `context:` starting with `buildkite/`. Only enforced while the matching organization setting is enabled.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_check_run_completed": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a GitHub check run completes. Useful for chaining CI workflows by triggering a Buildkite pipeline after another CI system finishes.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_create_event": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a branch or tag is created on GitHub.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_deployment_status_created": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a GitHub deployment status is created.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_converted_to_draft": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a pull request is converted to a draft.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_edited": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a pull request is edited (i.e. its title or description).",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_review_requested": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a review is requested on a pull request.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_review_dismissed": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a pull request review is dismissed.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_pull_request_review_submitted": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a pull request review is submitted.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_release_created": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a GitHub release is created (including drafts).",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_release_published": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a GitHub release is published.",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
					"build_release_released": schema.BoolAttribute{
						Computed:            true,
						Optional:            true,
						MarkdownDescription: "Whether to create a build when a GitHub release is published as final (excludes pre-releases and drafts).",
						PlanModifiers: []planmodifier.Bool{
							boolplanmodifier.UseNonNullStateForUnknown(),
						},
					},
				},
			},
		},
	}
}

func (p *pipelineResource) UpgradeState(ctx context.Context) map[int64]resource.StateUpgrader {
	pipelineV0 := pipelineSchemaV0()

	return map[int64]resource.StateUpgrader{
		// State upgrade implementation from Version 0 (prior Pipeline state version) to 1 (Schema.Version)
		0: {
			PriorSchema:   &pipelineV0,
			StateUpgrader: upgradePipelineStateV0toV1,
		},
	}
}

// ModifyPlan will modify the plan for the pipeline resource to handle setting the steps and pipeline_template_id
// attributes.
//
// These attributes are mutually exclusive and steps has a default value which must be handled.
// The mutal exclusion is already validated on the schema, so this function needs to determine which mode is being used;
// either "template" mode or "steps" mode. "template" mode is only ever enabled explicitly if the value for the
// pipeline_template_id is non-null, whereas "steps" mode can be implied with both attributes being null or explicit
// with "steps" being non-null.
//
// To further complicate things, this function is called twice per run: first during the planning phase before TF prints
// out a diff to the user for confirmation. The req.Config may contain unknown values at this point that derive from
// other unknowns (think string interpolation, etc.). If the user accepts the plan, this is called again with
// wholly-known req.Config values with any unknowns that can be resolved. Note: there may still be unknowns.
//
// Reference: https://github.com/hashicorp/terraform/blob/55600d815e0cde1a19e9cd319f52e1247033b8e0/docs/resource-instance-change-lifecycle.md
func (p *pipelineResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// if the entire plan is null, the resource is planned for destruction and we dont need to do anything
	if req.Plan.Raw.IsNull() {
		return
	}

	var configTemplate, configSteps types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("pipeline_template_id"), &configTemplate)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("steps"), &configSteps)...)

	// if we don't know either, return early
	if configTemplate.IsUnknown() || configSteps.IsUnknown() {
		return
	}

	// we are in "template" mode if the value is known (not null, ie a literal string) or unknown (derived from another
	// resource)
	templateMode := !configTemplate.IsNull()
	// explict steps if the value is not null
	explicitStepsMode := !templateMode && (!configSteps.IsNull())

	// "template" mode is enabled explicitly, but the value can be derived from other resources, meaning its value could be
	// "unknown". But if it is "null", we know the user has elected not to use a template. This means we are in one of the
	// "steps" modes.
	if !templateMode {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("pipeline_template_id"), types.StringNull())...)
		// if steps is not supplied, we are in "implicit steps mode" and we can set the value to the default
		if !explicitStepsMode {
			log.Println("`steps` and `pipeline_template_id` are both null. Using implicit steps mode.")
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("steps"), defaultSteps)...)
			return
		}
		return
	}

	// reaching here, we know we are in "template" mode. the value could be known or unknown (derived). either way, we
	// do not need to change it. but we do need to empty out the steps
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("steps"), types.StringNull())...)
}

func (p *pipelineResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state pipelineResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)

	if resp.Diagnostics.HasError() {
		return
	}

	validateFilterConditionWithTriggerMode(plan.ProviderSettings, &resp.Diagnostics)

	defaultTimeoutInMinutes := (*int)(unsafe.Pointer(plan.DefaultTimeoutInMinutes.ValueInt64Pointer()))
	maxTimeoutInMinutes := (*int)(unsafe.Pointer(plan.MaximumTimeoutInMinutes.ValueInt64Pointer()))

	input := PipelineUpdateInput{
		AllowRebuilds:                        plan.AllowRebuilds.ValueBool(),
		BranchConfiguration:                  plan.BranchConfiguration.ValueStringPointer(),
		CancelIntermediateBuilds:             plan.CancelIntermediateBuilds.ValueBool(),
		CancelIntermediateBuildsBranchFilter: plan.CancelIntermediateBuildsBranchFilter.ValueString(),
		CloneMirrorUrl:                       plan.CloneMirrorUrl.ValueStringPointer(),
		Color:                                plan.Color.ValueStringPointer(),
		ClusterId:                            plan.ClusterId.ValueStringPointer(),
		DefaultBranch:                        plan.DefaultBranch.ValueString(),
		DefaultTimeoutInMinutes:              defaultTimeoutInMinutes,
		Emoji:                                plan.Emoji.ValueStringPointer(),
		MaximumTimeoutInMinutes:              maxTimeoutInMinutes,
		Description:                          plan.Description.ValueString(),
		Id:                                   plan.Id.ValueString(),
		PipelineTemplateId:                   plan.PipelineTemplateId.ValueStringPointer(),
		Repository:                           PipelineRepositoryInput{Url: plan.Repository.ValueString()},
		SkipIntermediateBuilds:               plan.SkipIntermediateBuilds.ValueBool(),
		SkipIntermediateBuildsBranchFilter:   plan.SkipIntermediateBuildsBranchFilter.ValueString(),
		Steps:                                PipelineStepsInput{Yaml: plan.Steps.ValueString()},
		Tags:                                 getTagsFromSchema(&plan),
	}

	// Only send visibility if it has changed from the current state
	// This prevents unnecessary permission errors for non-admin users
	if !plan.Visibility.Equal(state.Visibility) {
		if !plan.Visibility.IsNull() {
			visibility := PipelineVisibility(plan.Visibility.ValueString())
			input.Visibility = visibility
		}
		// If plan.Visibility.IsNull() but state had a value, we omit it
		// This keeps the current API value rather than forcing a change
	}

	// pipelineUpdate can generate the slug from the name it is given and has no slug argument, so
	// with a custom slug the name goes to REST together with the slug below instead. Sending both
	// through pipelineUpdate and then REST left the pipeline on the generated slug in between, which
	// a job accepted in that window keeps for its whole run.
	var configSlug types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("slug"), &configSlug)...)
	customSlug := configSlug.ValueString()
	if customSlug == "" {
		input.Name = plan.Name.ValueString()
	}

	timeouts, diags := p.client.updateTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The unarchive below is the first mutation this method applies, so every path out from here
	// has to record what landed: returning without setting state would drop it, along with
	// everything the steps after it changed, and leave Terraform planning the same change again.
	// Deferred rather than called at each error path so a new early return cannot forget it.
	// state.Archived and useSlugValue are corrected by the step that owns them, and read here at
	// call time, so a step that never ran cannot persist the value the plan asked for. Getting that
	// wrong is invisible under -refresh=false, where the next plan sees no diff and the change is
	// never made at all.
	useSlugValue := state.Slug.ValueString()
	defer func() {
		state.Slug = types.StringValue(useSlugValue)
		resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
	}()

	// Unarchive before updating: the API rejects updates to archived pipelines.
	if state.Archived.ValueBool() && !plan.Archived.ValueBool() {
		err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
			_, archiveErr := unarchivePipeline(ctx, p.client.genqlient, plan.Id.ValueString())
			return retryContextError(archiveErr)
		})
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to update pipeline archive state",
				fmt.Sprintf("Unable to update pipeline archive state: %s", err.Error()),
			)
			return
		}
		state.Archived = types.BoolValue(false)
	}

	var response *updatePipelineResponse
	err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		var err error
		log.Printf("Updating pipeline %s ...", plan.Name.ValueString())
		response, err = updatePipeline(ctx, p.client.genqlient, input)
		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to update Pipeline",
			fmt.Sprintf("Unable to update Pipeline: %s", err.Error()),
		)
		return
	}

	// archived is null in state written before the attribute existed, because it was added without
	// a schema version bump, and the plan always has it known from the attribute's static default.
	// The response is the first thing in this method to have read the remote, so it settles the
	// null. Settling it to that default earlier would record the pipeline as unarchived on the
	// strength of nothing: one archived outside Terraform fails the update above, and the false
	// would still persist and leave the next plan no drift to unarchive it from. Staying null on
	// the paths that return before here costs nothing, because Terraform skips the planned against
	// applied consistency check on an apply that also returns an error.
	if state.Archived.IsNull() {
		state.Archived = types.BoolValue(response.PipelineUpdate.Pipeline.GetArchived())
	}

	// Archive last (see below): the REST API rejects updates to archived pipelines, so
	// the slug and provider settings REST calls must complete before archiving.
	archived := state.Archived
	needsArchive := !archived.ValueBool() && plan.Archived.ValueBool()

	useSlugValue = response.PipelineUpdate.Pipeline.Slug

	// Seed emoji from the plan first, so setPipelineModel keeps a "" that the API reads back as null
	state.Emoji = plan.Emoji
	setPipelineModel(&state, &response.PipelineUpdate.Pipeline)
	// The updatePipeline response predates the archive and unarchive mutations either side of it,
	// so its archived field reflects the old state. Carry across what the unarchive above already
	// established; the archive below sets it when it applies.
	state.Archived = archived

	if customSlug != "" {
		if _, err := updatePipelineSlug(ctx, response.PipelineUpdate.Pipeline.Slug, customSlug, plan.Name.ValueString(), p.client, timeouts); err != nil {
			resp.Diagnostics.AddError("Unable to set pipeline name and slug from REST", err.Error())
			return
		}

		useSlugValue = customSlug
		// Only the REST call carried the name, so the pipelineUpdate response predates any rename
		state.Name = plan.Name
	}

	if plan.DefaultTeamId.IsNull() && !state.DefaultTeamId.IsNull() {
		// if the plan is empty but was previously set, just remove the team
		// useSlugValue, not state.Slug: the latter comes from the pipelineUpdate response and so
		// predates the REST rename above, and findAndRemoveTeam looks the pipeline up by slug.
		removeCtx, cancel := mutationContext(ctx, timeouts)
		defer cancel()

		err = p.findAndRemoveTeam(removeCtx, state.DefaultTeamId.ValueString(), useSlugValue, "")
		if err != nil {
			resp.Diagnostics.AddError("Could not remove default team", err.Error())
			return
		}

		state.DefaultTeamId = types.StringNull()
	} else if plan.DefaultTeamId.ValueString() != state.DefaultTeamId.ValueString() {
		// If the planned default_team_id differs from the state, add the new one and remove the old one
		alreadyAttached := false
		err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
			alreadyAttached = false
			_, err := createTeamPipeline(ctx, p.client.genqlient, plan.DefaultTeamId.ValueString(), state.Id.ValueString(), PipelineAccessLevelsManageBuildAndRead)
			// A team that is already attached is what re-running this method looks like: the previous
			// apply attached it and then failed to detach the old one, which is the state this method
			// records so the next plan retries. Failing here instead would never reach that detach,
			// leaving both teams attached with no way forward, since Read keeps the recorded team
			// while it is still attached.
			if err != nil && isAlreadyExistsError(err) {
				alreadyAttached = true
				return nil
			}
			return retryContextError(err)
		})
		if err != nil {
			resp.Diagnostics.AddError("Could not attach new default team to pipeline", err.Error())
			return
		}

		// The team can also have been attached outside this resource, through buildkite_pipeline_team
		// or the web UI, at whatever access level that gave it. teamPipelineCreate leaves an existing
		// edge alone, so the access level has to be raised separately: without it the detach below
		// hands the pipeline to a default team that lacks the full access the attribute stands for,
		// and Read only warns about that, so the apply reports success.
		if alreadyAttached {
			accessCtx, cancel := mutationContext(ctx, timeouts)
			defer cancel()

			err = p.findAndSetTeamAccessLevel(accessCtx, plan.DefaultTeamId.ValueString(), useSlugValue, PipelineAccessLevelsManageBuildAndRead, "")
			if err != nil {
				resp.Diagnostics.AddError("Could not attach new default team to pipeline", err.Error())
				return
			}
		}

		// remove the old team
		previousTeamID := state.DefaultTeamId.ValueString()
		removeCtx, cancel := mutationContext(ctx, timeouts)
		defer cancel()

		err = p.findAndRemoveTeam(removeCtx, previousTeamID, useSlugValue, "")
		if err != nil {
			resp.Diagnostics.AddError("Could not remove previous default team", err.Error())
			return
		}

		// Only once the old team is detached, because both are attached until then. Recording the
		// new one first leaves the next plan with no diff to retry the detach from, and Read only
		// checks that the recorded team is still attached, so the old team would keep its access
		// with nothing left to surface it.
		// The plan rather than the mutation response, which only echoes the team it was given and
		// carries nothing to read when the attach had already applied.
		state.DefaultTeamId = plan.DefaultTeamId
	}

	if plan.ProviderSettings != nil {
		pipelineExtraInfo, err := updatePipelineExtraInfo(ctx, useSlugValue, plan.ProviderSettings, p.client, timeouts)
		if err != nil {
			resp.Diagnostics.AddError("Unable to set pipeline info from REST", err.Error())
			return
		}

		updatePipelineResourceExtraInfo(&state, &pipelineExtraInfo)
	} else {
		// no provider_settings provided
		state.ProviderSettings = plan.ProviderSettings
	}

	if !plan.GithubWebhooksEnabled.IsNull() && !plan.GithubWebhooksEnabled.Equal(state.GithubWebhooksEnabled) {
		if err := setPipelineGithubWebhooks(ctx, useSlugValue, plan.GithubWebhooksEnabled.ValueBool(), p.client, timeouts); err != nil {
			resp.Diagnostics.AddError("Unable to set pipeline GitHub webhooks", err.Error())
			return
		}
	}
	state.GithubWebhooksEnabled = plan.GithubWebhooksEnabled

	// Archive after all other updates: archiving earlier would make the REST calls
	// above fail with "Cannot update an archived pipeline".
	if needsArchive {
		err = retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
			_, archiveErr := archivePipeline(ctx, p.client.genqlient, plan.Id.ValueString())
			return retryContextError(archiveErr)
		})
		if err != nil {
			resp.Diagnostics.AddError(
				"Unable to update pipeline archive state",
				fmt.Sprintf("Unable to update pipeline archive state: %s", err.Error()),
			)
			return
		}
		state.Archived = types.BoolValue(true)
	}
}

// findAndRemoveTeam will try to find a team and remove its access from the pipeline
// we only know the teams ID but the API request to remove access requires the pipeline team connection ID, so we need to
// query all connected teams and check their ID matches
func (p *pipelineResource) findAndRemoveTeam(ctx context.Context, teamID string, pipelineSlug string, cursor string) error {
	slug := fmt.Sprintf("%s/%s", p.client.organization, pipelineSlug)
	teams, err := getPipelineTeams(ctx, p.client.genqlient, slug, cursor)
	if err != nil {
		return err
	}

	for _, team := range teams.Pipeline.Teams.Edges {
		if team.Node.Team.Id == teamID {
			_, err := deleteTeamPipeline(ctx, p.client.genqlient, team.Node.Id)
			if err != nil {
				return err
			}
			break
		}
	}

	// if there are more teams, recurse again with the next page
	if teams.Pipeline.Teams.PageInfo.HasNextPage {
		return p.findAndRemoveTeam(ctx, teamID, pipelineSlug, teams.Pipeline.Teams.PageInfo.EndCursor)
	}
	return nil
}

// findAndSetTeamAccessLevel raises an already attached team to accessLevel, which teamPipelineCreate
// does not do for an edge that already exists. Like the removal above it has to page through the
// connection, because the update takes the pipeline team connection ID rather than the team's.
// A team that turns out not to be attached is an error: the caller is about to record it as the
// default team, so reporting success would put a team in state that the pipeline does not have.
func (p *pipelineResource) findAndSetTeamAccessLevel(ctx context.Context, teamID string, pipelineSlug string, accessLevel PipelineAccessLevels, cursor string) error {
	slug := fmt.Sprintf("%s/%s", p.client.organization, pipelineSlug)
	teams, err := getPipelineTeams(ctx, p.client.genqlient, slug, cursor)
	if err != nil {
		return err
	}

	for _, team := range teams.Pipeline.Teams.Edges {
		if team.Node.Team.Id != teamID {
			continue
		}
		if team.Node.AccessLevel == accessLevel {
			return nil
		}
		_, err := updateTeamPipeline(ctx, p.client.genqlient, team.Node.Id, accessLevel)
		return err
	}

	if teams.Pipeline.Teams.PageInfo.HasNextPage {
		return p.findAndSetTeamAccessLevel(ctx, teamID, pipelineSlug, accessLevel, teams.Pipeline.Teams.PageInfo.EndCursor)
	}
	return fmt.Errorf("team with ID %s is not attached to the pipeline", teamID)
}

func (p *pipelineResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	// a pipeline slug is also accepted and resolved to the GraphQL ID
	if slug, ok := parsePipelineImportID(req.ID); ok {
		r, err := getPipelineId(ctx, p.client.genqlient, fmt.Sprintf("%s/%s", p.client.organization, slug))
		if err == nil && r.Pipeline.Id == "" {
			err = fmt.Errorf("no pipeline with that slug")
		}
		if err != nil {
			resp.Diagnostics.AddError("Unable to import pipeline", fmt.Sprintf("Could not find pipeline %q: %s", req.ID, err.Error()))
			return
		}
		req.ID = r.Pipeline.Id
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)

	// ImportStatePassthroughID only seeds the id attribute, so state.ProviderSettings
	// is always nil on the Read that follows import regardless of what's actually
	// configured on the pipeline. Mark this so Read knows to fetch provider_settings
	// once even though its state-based "did the user configure this" check can't see it yet.
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, "importRefreshProviderSettings", []byte(`{"pending": true}`))...)
}

func setPipelineModel(model *pipelineResourceModel, data pipelineResponse) {
	defaultTimeoutInMinutes := (*int64)(unsafe.Pointer(data.GetDefaultTimeoutInMinutes()))
	maximumTimeoutInMinutes := (*int64)(unsafe.Pointer(data.GetMaximumTimeoutInMinutes()))

	model.AllowRebuilds = types.BoolValue(data.GetAllowRebuilds())
	model.Archived = types.BoolValue(data.GetArchived())
	model.BadgeUrl = types.StringValue(data.GetBadgeURL())
	model.BranchConfiguration = types.StringPointerValue(data.GetBranchConfiguration())
	model.CancelIntermediateBuilds = types.BoolValue(data.GetCancelIntermediateBuilds())
	model.CancelIntermediateBuildsBranchFilter = types.StringValue(data.GetCancelIntermediateBuildsBranchFilter())
	model.CloneMirrorUrl = types.StringPointerValue(data.GetCloneMirrorUrl())
	model.ClusterId = types.StringPointerValue(data.GetCluster().Id)
	model.ClusterName = types.StringPointerValue(data.GetCluster().Name)
	model.Color = types.StringPointerValue(data.GetColor())
	model.DefaultBranch = types.StringValue(data.GetDefaultBranch())
	model.DefaultTimeoutInMinutes = types.Int64PointerValue(defaultTimeoutInMinutes)
	model.Description = types.StringValue(data.GetDescription())
	model.Emoji = refreshedStringValue(model.Emoji, data.GetEmoji())
	model.Id = types.StringValue(data.GetId())
	model.MaximumTimeoutInMinutes = types.Int64PointerValue(maximumTimeoutInMinutes)
	model.Name = types.StringValue(data.GetName())
	model.Repository = types.StringValue(data.GetRepository().Url)
	model.SkipIntermediateBuilds = types.BoolValue(data.GetSkipIntermediateBuilds())
	model.SkipIntermediateBuildsBranchFilter = types.StringValue(data.GetSkipIntermediateBuildsBranchFilter())
	model.Slug = types.StringValue(data.GetSlug())
	model.UUID = types.StringValue(data.GetPipelineUuid())
	model.Visibility = types.StringValue(string(data.GetVisibility()))
	model.WebhookUrl = types.StringValue(data.GetWebhookURL())

	// only set template or steps. steps is always updated even if using a template, but its redundant and creates
	// complications later
	if data.GetPipelineTemplate().Id != nil {
		model.PipelineTemplateId = types.StringPointerValue(data.GetPipelineTemplate().Id)
		model.Steps = types.StringNull()
	} else {
		model.Steps = types.StringValue(data.GetSteps().Yaml)
		model.PipelineTemplateId = types.StringNull()
	}

	tags := make([]types.String, len(data.GetTags()))
	for i, tag := range data.GetTags() {
		tags[i] = types.StringValue(tag.Label)
	}
	model.Tags = tags
}

// As of December 23, 2024, `pipelineCreate` and `pipelineUpdate` GraphQL Mutations are lacking support the following properties:
// - provider_settings
// - slug
// We fallback to REST API for secondary calls to set/update these properties.

// PipelineExtraInfo is used to manage pipeline attributes that are not exposed via GraphQL API.
type PipelineExtraInfo struct {
	Provider struct {
		Settings PipelineExtraSettings `json:"settings"`
	} `json:"provider"`
	Slug string `json:"slug"`
}

type PipelineSlug struct {
	Name string `json:"name,omitempty"`
	Slug string `json:"slug"`
}

type PipelineExtraSettings struct {
	TriggerMode                             *string `json:"trigger_mode,omitempty"`
	BuildIssues                             *bool   `json:"build_issues,omitempty"`
	BuildPullRequests                       *bool   `json:"build_pull_requests,omitempty"`
	PullRequestBranchFilterEnabled          *bool   `json:"pull_request_branch_filter_enabled,omitempty"`
	PullRequestBranchFilterConfiguration    *string `json:"pull_request_branch_filter_configuration,omitempty"`
	SkipBuildsForExistingCommits            *bool   `json:"skip_builds_for_existing_commits,omitempty"`
	SkipPullRequestBuildsForExistingCommits *bool   `json:"skip_pull_request_builds_for_existing_commits,omitempty"`
	BuildPullRequestReadyForReview          *bool   `json:"build_pull_request_ready_for_review,omitempty"`
	BuildPullRequestMergeCommits            *bool   `json:"build_pull_request_merge_commits,omitempty"`
	BuildPullRequestBaseBranchChanged       *bool   `json:"build_pull_request_base_branch_changed,omitempty"`
	BuildPullRequestLabelsChanged           *bool   `json:"build_pull_request_labels_changed,omitempty"`
	BuildPullRequestForks                   *bool   `json:"build_pull_request_forks,omitempty"`
	PrefixPullRequestForkBranchNames        *bool   `json:"prefix_pull_request_fork_branch_names,omitempty"`
	BuildBranches                           *bool   `json:"build_branches,omitempty"`
	BuildTags                               *bool   `json:"build_tags,omitempty"`
	CancelDeletedBranchBuilds               *bool   `json:"cancel_deleted_branch_builds,omitempty"`
	FilterEnabled                           *bool   `json:"filter_enabled,omitempty"`
	FilterCondition                         *string `json:"filter_condition,omitempty"`
	PublishCommitStatus                     *bool   `json:"publish_commit_status,omitempty"`
	PublishBlockedAsPending                 *bool   `json:"publish_blocked_as_pending,omitempty"`
	PublishCommitStatusPerStep              *bool   `json:"publish_commit_status_per_step,omitempty"`
	UseStepKeyAsCommitStatus                *bool   `json:"use_step_key_as_commit_status,omitempty"`
	SeparatePullRequestStatuses             *bool   `json:"separate_pull_request_statuses,omitempty"`
	IgnoreDefaultBranchPullRequests         *bool   `json:"ignore_default_branch_pull_requests,omitempty"`
	BuildMergeGroupChecksRequested          *bool   `json:"build_merge_group_checks_requested,omitempty"`
	CancelWhenMergeGroupDestroyed           *bool   `json:"cancel_when_merge_group_destroyed,omitempty"`
	UseMergeGroupBaseCommitForGitDiffBase   *bool   `json:"use_merge_group_base_commit_for_git_diff_base,omitempty"`
	BuildIssueCommentCreated                *bool   `json:"build_issue_comment_created,omitempty"`
	IssueCommentCommandWord                 *string `json:"issue_comment_command_word,omitempty"`
	IssueCommentMatchMode                   *string `json:"issue_comment_match_mode,omitempty"`
	BuildPullRequestReviewCommentCreated    *bool   `json:"build_pull_request_review_comment_created,omitempty"`
	ReviewCommentCommandWord                *string `json:"review_comment_command_word,omitempty"`
	ReviewCommentMatchMode                  *string `json:"review_comment_match_mode,omitempty"`
	BuildPullRequestDequeued                *bool   `json:"build_pull_request_dequeued,omitempty"`
	BuildPullRequestReopened                *bool   `json:"build_pull_request_reopened,omitempty"`
	BuildPullRequestStacks                  *bool   `json:"build_pull_request_stacks,omitempty"`
	GithubWorkflowAccessTokensEnabled       *bool   `json:"github_workflow_access_tokens_enabled,omitempty"`
	SkipBuildsForClosedPullRequests         *bool   `json:"skip_builds_for_closed_pull_requests,omitempty"`
	PreventCustomStatusesBuildkitePrefix    *bool   `json:"prevent_custom_statuses_from_using_buildkite_prefix,omitempty"`
	BuildCheckRunCompleted                  *bool   `json:"build_check_run_completed,omitempty"`
	BuildCreateEvent                        *bool   `json:"build_create_event,omitempty"`
	BuildDeploymentStatusCreated            *bool   `json:"build_deployment_status_created,omitempty"`
	BuildPullRequestConvertedToDraft        *bool   `json:"build_pull_request_converted_to_draft,omitempty"`
	BuildPullRequestEdited                  *bool   `json:"build_pull_request_edited,omitempty"`
	BuildPullRequestReviewRequested         *bool   `json:"build_pull_request_review_requested,omitempty"`
	BuildPullRequestReviewDismissed         *bool   `json:"build_pull_request_review_dismissed,omitempty"`
	BuildPullRequestReviewSubmitted         *bool   `json:"build_pull_request_review_submitted,omitempty"`
	BuildReleaseCreated                     *bool   `json:"build_release_created,omitempty"`
	BuildReleasePublished                   *bool   `json:"build_release_published,omitempty"`
	BuildReleaseReleased                    *bool   `json:"build_release_released,omitempty"`
}

// updatePipelineSlug sets the slug, and renames the pipeline in the same request when name is set
func updatePipelineSlug(ctx context.Context, slug string, updatedSlug string, name string, client *Client, timeouts time.Duration) (PipelineExtraInfo, error) {
	payload := PipelineSlug{
		Name: name,
		Slug: updatedSlug,
	}

	var pipelineExtraInfo PipelineExtraInfo

	if len(updatedSlug) > 0 {
		err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
			err := client.makeRequest(ctx, http.MethodPatch, fmt.Sprintf("/v2/organizations/%s/pipelines/%s", client.organization, slug), payload, &pipelineExtraInfo)
			return retryContextError(err)
		})
		if err != nil {
			return pipelineExtraInfo, err
		}
	}
	return pipelineExtraInfo, nil
}

// knownBoolPointer is nil for a null or unknown value so the setting is left out of the request and keeps the API default
func knownBoolPointer(value types.Bool) *bool {
	if value.IsUnknown() {
		return nil
	}
	return value.ValueBoolPointer()
}

func updatePipelineExtraInfo(ctx context.Context, slug string, settings *providerSettingsModel, client *Client, timeouts time.Duration) (PipelineExtraInfo, error) {
	payload := map[string]any{
		"provider_settings": PipelineExtraSettings{
			TriggerMode:                             settings.TriggerMode.ValueStringPointer(),
			BuildIssues:                             settings.BuildIssues.ValueBoolPointer(),
			BuildPullRequests:                       settings.BuildPullRequests.ValueBoolPointer(),
			PullRequestBranchFilterEnabled:          settings.PullRequestBranchFilterEnabled.ValueBoolPointer(),
			PullRequestBranchFilterConfiguration:    settings.PullRequestBranchFilterConfiguration.ValueStringPointer(),
			SkipBuildsForExistingCommits:            settings.SkipBuildsForExistingCommits.ValueBoolPointer(),
			SkipPullRequestBuildsForExistingCommits: knownBoolPointer(settings.SkipPullRequestBuildsForExistingCommits),
			BuildPullRequestReadyForReview:          knownBoolPointer(settings.BuildPullRequestReadyForReview),
			BuildPullRequestMergeCommits:            settings.BuildPullRequestMergeCommits.ValueBoolPointer(),
			BuildPullRequestLabelsChanged:           knownBoolPointer(settings.BuildPullRequestLabelsChanged),
			BuildPullRequestBaseBranchChanged:       knownBoolPointer(settings.BuildPullRequestBaseBranchChanged),
			BuildPullRequestForks:                   settings.BuildPullRequestForks.ValueBoolPointer(),
			PrefixPullRequestForkBranchNames:        settings.PrefixPullRequestForkBranchNames.ValueBoolPointer(),
			BuildBranches:                           settings.BuildBranches.ValueBoolPointer(),
			BuildTags:                               settings.BuildTags.ValueBoolPointer(),
			CancelDeletedBranchBuilds:               settings.CancelDeletedBranchBuilds.ValueBoolPointer(),
			FilterEnabled:                           settings.FilterEnabled.ValueBoolPointer(),
			FilterCondition:                         settings.FilterCondition.ValueStringPointer(),
			PublishCommitStatus:                     settings.PublishCommitStatus.ValueBoolPointer(),
			PublishBlockedAsPending:                 settings.PublishBlockedAsPending.ValueBoolPointer(),
			PublishCommitStatusPerStep:              settings.PublishCommitStatusPerStep.ValueBoolPointer(),
			UseStepKeyAsCommitStatus:                settings.UseStepKeyAsCommitStatus.ValueBoolPointer(),
			SeparatePullRequestStatuses:             settings.SeparatePullRequestStatuses.ValueBoolPointer(),
			IgnoreDefaultBranchPullRequests:         settings.IgnoreDefaultBranchPullRequests.ValueBoolPointer(),
			BuildMergeGroupChecksRequested:          settings.BuildMergeGroupChecksRequested.ValueBoolPointer(),
			CancelWhenMergeGroupDestroyed:           settings.CancelWhenMergeGroupDestroyed.ValueBoolPointer(),
			UseMergeGroupBaseCommitForGitDiffBase:   settings.UseMergeGroupBaseCommitForGitDiffBase.ValueBoolPointer(),
			BuildIssueCommentCreated:                settings.BuildIssueCommentCreated.ValueBoolPointer(),
			IssueCommentCommandWord:                 settings.IssueCommentCommandWord.ValueStringPointer(),
			IssueCommentMatchMode:                   settings.IssueCommentMatchMode.ValueStringPointer(),
			BuildPullRequestReviewCommentCreated:    settings.BuildPullRequestReviewCommentCreated.ValueBoolPointer(),
			ReviewCommentCommandWord:                settings.ReviewCommentCommandWord.ValueStringPointer(),
			ReviewCommentMatchMode:                  settings.ReviewCommentMatchMode.ValueStringPointer(),
			BuildPullRequestDequeued:                settings.BuildPullRequestDequeued.ValueBoolPointer(),
			BuildPullRequestReopened:                knownBoolPointer(settings.BuildPullRequestReopened),
			BuildPullRequestStacks:                  knownBoolPointer(settings.BuildPullRequestStacks),
			GithubWorkflowAccessTokensEnabled:       knownBoolPointer(settings.GithubWorkflowAccessTokensEnabled),
			SkipBuildsForClosedPullRequests:         knownBoolPointer(settings.SkipBuildsForClosedPullRequests),
			PreventCustomStatusesBuildkitePrefix:    knownBoolPointer(settings.PreventCustomStatusesBuildkitePrefix),
			BuildCheckRunCompleted:                  settings.BuildCheckRunCompleted.ValueBoolPointer(),
			BuildCreateEvent:                        settings.BuildCreateEvent.ValueBoolPointer(),
			BuildDeploymentStatusCreated:            settings.BuildDeploymentStatusCreated.ValueBoolPointer(),
			BuildPullRequestConvertedToDraft:        settings.BuildPullRequestConvertedToDraft.ValueBoolPointer(),
			BuildPullRequestEdited:                  knownBoolPointer(settings.BuildPullRequestEdited),
			BuildPullRequestReviewRequested:         settings.BuildPullRequestReviewRequested.ValueBoolPointer(),
			BuildPullRequestReviewDismissed:         settings.BuildPullRequestReviewDismissed.ValueBoolPointer(),
			BuildPullRequestReviewSubmitted:         knownBoolPointer(settings.BuildPullRequestReviewSubmitted),
			BuildReleaseCreated:                     settings.BuildReleaseCreated.ValueBoolPointer(),
			BuildReleasePublished:                   settings.BuildReleasePublished.ValueBoolPointer(),
			BuildReleaseReleased:                    settings.BuildReleaseReleased.ValueBoolPointer(),
		},
	}

	var pipelineExtraInfo PipelineExtraInfo
	err := retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		err := client.makeRequest(ctx, http.MethodPatch, fmt.Sprintf("/v2/organizations/%s/pipelines/%s", client.organization, slug), payload, &pipelineExtraInfo)
		return retryContextError(err)
	})
	if err != nil {
		return pipelineExtraInfo, err
	}
	return pipelineExtraInfo, nil
}

func getPipelineGithubWebhooks(ctx context.Context, slug string, client *Client, timeouts time.Duration) (bool, error) {
	// A lookup changes nothing, so it takes the plain timeout rather than mutationContext.
	requestCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()

	var webhooks struct {
		Enabled bool `json:"enabled"`
	}
	err := retry.RetryContext(requestCtx, timeouts, func() *retry.RetryError {
		err := client.makeRequest(requestCtx, "GET", fmt.Sprintf("/v2/organizations/%s/pipelines/%s/github-webhooks", client.organization, slug), nil, &webhooks)
		return retryContextError(err)
	})
	return webhooks.Enabled, err
}

func setPipelineGithubWebhooks(ctx context.Context, slug string, enabled bool, client *Client, timeouts time.Duration) error {
	method := "DELETE"
	if enabled {
		method = "PUT"
	}
	var response map[string]any
	return retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		err := client.makeRequest(ctx, method, fmt.Sprintf("/v2/organizations/%s/pipelines/%s/github-webhooks", client.organization, slug), nil, &response)
		return retryContextError(err)
	})
}

func getTagsFromSchema(plan *pipelineResourceModel) []PipelineTagInput {
	tags := make([]PipelineTagInput, len(plan.Tags))
	for i, tag := range plan.Tags {
		tags[i] = PipelineTagInput{
			Label: tag.ValueString(),
		}
	}
	return tags
}

// updatePipelineResourceExtraInfo updates the terraform resource with data received from Buildkite REST API
func updatePipelineResourceExtraInfo(state *pipelineResourceModel, pipeline *PipelineExtraInfo) {
	s := pipeline.Provider.Settings

	state.ProviderSettings = &providerSettingsModel{
		TriggerMode:                             types.StringPointerValue(s.TriggerMode),
		BuildIssues:                             types.BoolPointerValue(s.BuildIssues),
		BuildPullRequests:                       types.BoolPointerValue(s.BuildPullRequests),
		PullRequestBranchFilterEnabled:          types.BoolPointerValue(s.PullRequestBranchFilterEnabled),
		PullRequestBranchFilterConfiguration:    types.StringPointerValue(s.PullRequestBranchFilterConfiguration),
		SkipBuildsForExistingCommits:            types.BoolPointerValue(s.SkipBuildsForExistingCommits),
		SkipPullRequestBuildsForExistingCommits: types.BoolPointerValue(s.SkipPullRequestBuildsForExistingCommits),
		BuildPullRequestReadyForReview:          types.BoolPointerValue(s.BuildPullRequestReadyForReview),
		BuildPullRequestMergeCommits:            types.BoolPointerValue(s.BuildPullRequestMergeCommits),
		BuildPullRequestLabelsChanged:           types.BoolPointerValue(s.BuildPullRequestLabelsChanged),
		BuildPullRequestBaseBranchChanged:       types.BoolPointerValue(s.BuildPullRequestBaseBranchChanged),
		BuildPullRequestForks:                   types.BoolPointerValue(s.BuildPullRequestForks),
		PrefixPullRequestForkBranchNames:        types.BoolPointerValue(s.PrefixPullRequestForkBranchNames),
		BuildBranches:                           types.BoolPointerValue(s.BuildBranches),
		BuildTags:                               types.BoolPointerValue(s.BuildTags),
		CancelDeletedBranchBuilds:               types.BoolPointerValue(s.CancelDeletedBranchBuilds),
		FilterEnabled:                           types.BoolPointerValue(s.FilterEnabled),
		FilterCondition:                         types.StringPointerValue(s.FilterCondition),
		PublishCommitStatus:                     types.BoolPointerValue(s.PublishCommitStatus),
		PublishBlockedAsPending:                 types.BoolPointerValue(s.PublishBlockedAsPending),
		PublishCommitStatusPerStep:              types.BoolPointerValue(s.PublishCommitStatusPerStep),
		UseStepKeyAsCommitStatus:                types.BoolPointerValue(s.UseStepKeyAsCommitStatus),
		SeparatePullRequestStatuses:             types.BoolPointerValue(s.SeparatePullRequestStatuses),
		IgnoreDefaultBranchPullRequests:         types.BoolPointerValue(s.IgnoreDefaultBranchPullRequests),
		BuildMergeGroupChecksRequested:          types.BoolPointerValue(s.BuildMergeGroupChecksRequested),
		CancelWhenMergeGroupDestroyed:           types.BoolPointerValue(s.CancelWhenMergeGroupDestroyed),
		UseMergeGroupBaseCommitForGitDiffBase:   types.BoolPointerValue(s.UseMergeGroupBaseCommitForGitDiffBase),
		BuildIssueCommentCreated:                types.BoolPointerValue(s.BuildIssueCommentCreated),
		IssueCommentCommandWord:                 types.StringPointerValue(s.IssueCommentCommandWord),
		IssueCommentMatchMode:                   matchModeFromREST(s.IssueCommentMatchMode),
		BuildPullRequestReviewCommentCreated:    types.BoolPointerValue(s.BuildPullRequestReviewCommentCreated),
		ReviewCommentCommandWord:                types.StringPointerValue(s.ReviewCommentCommandWord),
		ReviewCommentMatchMode:                  matchModeFromREST(s.ReviewCommentMatchMode),
		BuildPullRequestDequeued:                types.BoolPointerValue(s.BuildPullRequestDequeued),
		BuildPullRequestReopened:                types.BoolPointerValue(s.BuildPullRequestReopened),
		BuildPullRequestStacks:                  types.BoolPointerValue(s.BuildPullRequestStacks),
		GithubWorkflowAccessTokensEnabled:       types.BoolPointerValue(s.GithubWorkflowAccessTokensEnabled),
		SkipBuildsForClosedPullRequests:         types.BoolPointerValue(s.SkipBuildsForClosedPullRequests),
		PreventCustomStatusesBuildkitePrefix:    types.BoolPointerValue(s.PreventCustomStatusesBuildkitePrefix),
		BuildCheckRunCompleted:                  types.BoolPointerValue(s.BuildCheckRunCompleted),
		BuildCreateEvent:                        types.BoolPointerValue(s.BuildCreateEvent),
		BuildDeploymentStatusCreated:            types.BoolPointerValue(s.BuildDeploymentStatusCreated),
		BuildPullRequestConvertedToDraft:        types.BoolPointerValue(s.BuildPullRequestConvertedToDraft),
		BuildPullRequestEdited:                  types.BoolPointerValue(s.BuildPullRequestEdited),
		BuildPullRequestReviewRequested:         types.BoolPointerValue(s.BuildPullRequestReviewRequested),
		BuildPullRequestReviewDismissed:         types.BoolPointerValue(s.BuildPullRequestReviewDismissed),
		BuildPullRequestReviewSubmitted:         types.BoolPointerValue(s.BuildPullRequestReviewSubmitted),
		BuildReleaseCreated:                     types.BoolPointerValue(s.BuildReleaseCreated),
		BuildReleasePublished:                   types.BoolPointerValue(s.BuildReleasePublished),
		BuildReleaseReleased:                    types.BoolPointerValue(s.BuildReleaseReleased),
	}
}

// matchModeFromREST reads an unset match mode, which the REST API returns as "", as null so it agrees with the GraphQL read
func matchModeFromREST(m *string) types.String {
	if m == nil || *m == "" {
		return types.StringNull()
	}
	return types.StringValue(*m)
}

// matchModeToString converts a GraphQL CommandWordMatchMode enum (EXACT/CONTAINS) into the
// lowercase string value (exact/contains) used by the provider_settings schema/validator.
func matchModeToString(m *CommandWordMatchMode) types.String {
	if m == nil {
		return types.StringNull()
	}
	return types.StringValue(strings.ToLower(string(*m)))
}

// mapProviderSettingsFromGraphQL converts the repository provider settings returned by the
// RepositoryProviderSettingsFields fragment into a providerSettingsModel. It mirrors the REST
// mapping in updatePipelineResourceExtraInfo so that reading via GraphQL is value-equivalent.
// Fields a provider does not expose are left null. Returns nil if the provider is unset or not a
// recognised type.
func mapProviderSettingsFromGraphQL(repo RepositoryProviderSettingsFields) *providerSettingsModel {
	switch provider := repo.GetProvider().(type) {
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderGithub:
		s := provider.Settings
		return &providerSettingsModel{
			TriggerMode:                             types.StringPointerValue(s.TriggerMode),
			BuildIssues:                             types.BoolPointerValue(s.BuildIssues),
			BuildPullRequests:                       types.BoolPointerValue(s.BuildPullRequests),
			PullRequestBranchFilterEnabled:          types.BoolPointerValue(s.PullRequestBranchFilterEnabled),
			PullRequestBranchFilterConfiguration:    types.StringPointerValue(s.PullRequestBranchFilterConfiguration),
			SkipBuildsForExistingCommits:            types.BoolPointerValue(s.SkipBuildsForExistingCommits),
			SkipPullRequestBuildsForExistingCommits: types.BoolPointerValue(s.SkipPullRequestBuildsForExistingCommits),
			BuildPullRequestReadyForReview:          types.BoolPointerValue(s.BuildPullRequestReadyForReview),
			BuildPullRequestMergeCommits:            types.BoolPointerValue(s.BuildPullRequestMergeCommits),
			BuildPullRequestLabelsChanged:           types.BoolPointerValue(s.BuildPullRequestLabelsChanged),
			BuildPullRequestBaseBranchChanged:       types.BoolPointerValue(s.BuildPullRequestBaseBranchChanged),
			BuildPullRequestForks:                   types.BoolPointerValue(s.BuildPullRequestForks),
			PrefixPullRequestForkBranchNames:        types.BoolPointerValue(s.PrefixPullRequestForkBranchNames),
			BuildBranches:                           types.BoolPointerValue(s.BuildBranches),
			BuildTags:                               types.BoolPointerValue(s.BuildTags),
			CancelDeletedBranchBuilds:               types.BoolPointerValue(s.CancelDeletedBranchBuilds),
			FilterEnabled:                           types.BoolPointerValue(s.FilterEnabled),
			FilterCondition:                         types.StringPointerValue(s.FilterCondition),
			PublishCommitStatus:                     types.BoolPointerValue(s.PublishCommitStatus),
			PublishBlockedAsPending:                 types.BoolPointerValue(s.PublishBlockedAsPending),
			PublishCommitStatusPerStep:              types.BoolPointerValue(s.PublishCommitStatusPerStep),
			SeparatePullRequestStatuses:             types.BoolPointerValue(s.SeparatePullRequestStatuses),
			IgnoreDefaultBranchPullRequests:         types.BoolPointerValue(s.IgnoreDefaultBranchPullRequests),
			BuildMergeGroupChecksRequested:          types.BoolPointerValue(s.BuildMergeGroupChecksRequested),
			CancelWhenMergeGroupDestroyed:           types.BoolPointerValue(s.CancelWhenMergeGroupDestroyed),
			UseMergeGroupBaseCommitForGitDiffBase:   types.BoolPointerValue(s.UseMergeGroupBaseCommitForGitDiffBase),
			BuildIssueCommentCreated:                types.BoolPointerValue(s.BuildIssueCommentCreated),
			IssueCommentCommandWord:                 types.StringPointerValue(s.IssueCommentCommandWord),
			IssueCommentMatchMode:                   matchModeToString(s.IssueCommentMatchMode),
			BuildPullRequestReviewCommentCreated:    types.BoolPointerValue(s.BuildPullRequestReviewCommentCreated),
			ReviewCommentCommandWord:                types.StringPointerValue(s.ReviewCommentCommandWord),
			ReviewCommentMatchMode:                  matchModeToString(s.ReviewCommentMatchMode),
			BuildPullRequestDequeued:                types.BoolPointerValue(s.BuildPullRequestDequeued),
			BuildPullRequestReopened:                types.BoolPointerValue(s.BuildPullRequestReopened),
			BuildPullRequestStacks:                  types.BoolPointerValue(s.BuildPullRequestStacks),
			GithubWorkflowAccessTokensEnabled:       types.BoolPointerValue(s.GithubWorkflowAccessTokensEnabled),
			SkipBuildsForClosedPullRequests:         types.BoolPointerValue(s.SkipBuildsForClosedPullRequests),
			PreventCustomStatusesBuildkitePrefix:    types.BoolPointerValue(s.PreventCustomStatusesFromUsingBuildkitePrefix),
			UseStepKeyAsCommitStatus:                types.BoolPointerValue(s.UseStepKeyAsCommitStatus),
			BuildCheckRunCompleted:                  types.BoolPointerValue(s.BuildCheckRunCompleted),
			BuildCreateEvent:                        types.BoolPointerValue(s.BuildCreateEvent),
			BuildDeploymentStatusCreated:            types.BoolPointerValue(s.BuildDeploymentStatusCreated),
			BuildPullRequestConvertedToDraft:        types.BoolPointerValue(s.BuildPullRequestConvertedToDraft),
			BuildPullRequestEdited:                  types.BoolPointerValue(s.BuildPullRequestEdited),
			BuildPullRequestReviewRequested:         types.BoolPointerValue(s.BuildPullRequestReviewRequested),
			BuildPullRequestReviewDismissed:         types.BoolPointerValue(s.BuildPullRequestReviewDismissed),
			BuildPullRequestReviewSubmitted:         types.BoolPointerValue(s.BuildPullRequestReviewSubmitted),
			BuildReleaseCreated:                     types.BoolPointerValue(s.BuildReleaseCreated),
			BuildReleasePublished:                   types.BoolPointerValue(s.BuildReleasePublished),
			BuildReleaseReleased:                    types.BoolPointerValue(s.BuildReleaseReleased),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderGithubEnterprise:
		s := provider.Settings
		return &providerSettingsModel{
			TriggerMode:                             types.StringPointerValue(s.TriggerMode),
			BuildIssues:                             types.BoolPointerValue(s.BuildIssues),
			BuildPullRequests:                       types.BoolPointerValue(s.BuildPullRequests),
			PullRequestBranchFilterEnabled:          types.BoolPointerValue(s.PullRequestBranchFilterEnabled),
			PullRequestBranchFilterConfiguration:    types.StringPointerValue(s.PullRequestBranchFilterConfiguration),
			SkipBuildsForExistingCommits:            types.BoolPointerValue(s.SkipBuildsForExistingCommits),
			SkipPullRequestBuildsForExistingCommits: types.BoolPointerValue(s.SkipPullRequestBuildsForExistingCommits),
			BuildPullRequestReadyForReview:          types.BoolPointerValue(s.BuildPullRequestReadyForReview),
			BuildPullRequestMergeCommits:            types.BoolPointerValue(s.BuildPullRequestMergeCommits),
			BuildPullRequestLabelsChanged:           types.BoolPointerValue(s.BuildPullRequestLabelsChanged),
			BuildPullRequestBaseBranchChanged:       types.BoolPointerValue(s.BuildPullRequestBaseBranchChanged),
			BuildPullRequestForks:                   types.BoolPointerValue(s.BuildPullRequestForks),
			PrefixPullRequestForkBranchNames:        types.BoolPointerValue(s.PrefixPullRequestForkBranchNames),
			BuildBranches:                           types.BoolPointerValue(s.BuildBranches),
			BuildTags:                               types.BoolPointerValue(s.BuildTags),
			CancelDeletedBranchBuilds:               types.BoolPointerValue(s.CancelDeletedBranchBuilds),
			FilterEnabled:                           types.BoolPointerValue(s.FilterEnabled),
			FilterCondition:                         types.StringPointerValue(s.FilterCondition),
			PublishCommitStatus:                     types.BoolPointerValue(s.PublishCommitStatus),
			PublishBlockedAsPending:                 types.BoolPointerValue(s.PublishBlockedAsPending),
			PublishCommitStatusPerStep:              types.BoolPointerValue(s.PublishCommitStatusPerStep),
			SeparatePullRequestStatuses:             types.BoolPointerValue(s.SeparatePullRequestStatuses),
			IgnoreDefaultBranchPullRequests:         types.BoolPointerValue(s.IgnoreDefaultBranchPullRequests),
			BuildMergeGroupChecksRequested:          types.BoolPointerValue(s.BuildMergeGroupChecksRequested),
			CancelWhenMergeGroupDestroyed:           types.BoolPointerValue(s.CancelWhenMergeGroupDestroyed),
			UseMergeGroupBaseCommitForGitDiffBase:   types.BoolPointerValue(s.UseMergeGroupBaseCommitForGitDiffBase),
			BuildIssueCommentCreated:                types.BoolPointerValue(s.BuildIssueCommentCreated),
			IssueCommentCommandWord:                 types.StringPointerValue(s.IssueCommentCommandWord),
			IssueCommentMatchMode:                   matchModeToString(s.IssueCommentMatchMode),
			BuildPullRequestReviewCommentCreated:    types.BoolPointerValue(s.BuildPullRequestReviewCommentCreated),
			ReviewCommentCommandWord:                types.StringPointerValue(s.ReviewCommentCommandWord),
			ReviewCommentMatchMode:                  matchModeToString(s.ReviewCommentMatchMode),
			BuildPullRequestDequeued:                types.BoolPointerValue(s.BuildPullRequestDequeued),
			BuildPullRequestReopened:                types.BoolPointerValue(s.BuildPullRequestReopened),
			BuildPullRequestStacks:                  types.BoolPointerValue(s.BuildPullRequestStacks),
			GithubWorkflowAccessTokensEnabled:       types.BoolPointerValue(s.GithubWorkflowAccessTokensEnabled),
			SkipBuildsForClosedPullRequests:         types.BoolPointerValue(s.SkipBuildsForClosedPullRequests),
			PreventCustomStatusesBuildkitePrefix:    types.BoolPointerValue(s.PreventCustomStatusesFromUsingBuildkitePrefix),
			UseStepKeyAsCommitStatus:                types.BoolPointerValue(s.UseStepKeyAsCommitStatus),
			BuildCheckRunCompleted:                  types.BoolPointerValue(s.BuildCheckRunCompleted),
			BuildCreateEvent:                        types.BoolPointerValue(s.BuildCreateEvent),
			BuildDeploymentStatusCreated:            types.BoolPointerValue(s.BuildDeploymentStatusCreated),
			BuildPullRequestConvertedToDraft:        types.BoolPointerValue(s.BuildPullRequestConvertedToDraft),
			BuildPullRequestEdited:                  types.BoolPointerValue(s.BuildPullRequestEdited),
			BuildPullRequestReviewRequested:         types.BoolPointerValue(s.BuildPullRequestReviewRequested),
			BuildPullRequestReviewDismissed:         types.BoolPointerValue(s.BuildPullRequestReviewDismissed),
			BuildPullRequestReviewSubmitted:         types.BoolPointerValue(s.BuildPullRequestReviewSubmitted),
			BuildReleaseCreated:                     types.BoolPointerValue(s.BuildReleaseCreated),
			BuildReleasePublished:                   types.BoolPointerValue(s.BuildReleasePublished),
			BuildReleaseReleased:                    types.BoolPointerValue(s.BuildReleaseReleased),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderBitbucket:
		s := provider.Settings
		return &providerSettingsModel{
			BuildBranches:                           types.BoolPointerValue(s.BuildBranches),
			BuildPullRequests:                       types.BoolPointerValue(s.BuildPullRequests),
			BuildTags:                               types.BoolPointerValue(s.BuildTags),
			CancelDeletedBranchBuilds:               types.BoolPointerValue(s.Canceldeletedbranchbuilds),
			FilterCondition:                         types.StringPointerValue(s.FilterCondition),
			FilterEnabled:                           types.BoolPointerValue(s.FilterEnabled),
			IgnoreDefaultBranchPullRequests:         types.BoolPointerValue(s.IgnoreDefaultBranchPullRequests),
			PublishCommitStatus:                     types.BoolPointerValue(s.PublishCommitStatus),
			PublishCommitStatusPerStep:              types.BoolPointerValue(s.PublishCommitStatusPerStep),
			PullRequestBranchFilterConfiguration:    types.StringPointerValue(s.PullRequestBranchFilterConfiguration),
			PullRequestBranchFilterEnabled:          types.BoolPointerValue(s.PullRequestBranchFilterEnabled),
			SkipBuildsForExistingCommits:            types.BoolPointerValue(s.Skipbuildsforexistingcommits),
			SkipPullRequestBuildsForExistingCommits: types.BoolPointerValue(s.SkipPullRequestBuildsForExistingCommits),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderBitbucketServer:
		s := provider.Settings
		return &providerSettingsModel{
			BuildBranches:     types.BoolPointerValue(s.BuildBranches),
			BuildPullRequests: types.BoolPointerValue(s.BuildPullRequests),
			BuildTags:         types.BoolPointerValue(s.BuildTags),
			FilterCondition:   types.StringPointerValue(s.FilterCondition),
			FilterEnabled:     types.BoolPointerValue(s.FilterEnabled),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderGitlab:
		s := provider.Settings
		return &providerSettingsModel{
			FilterCondition: types.StringPointerValue(s.FilterCondition),
			FilterEnabled:   types.BoolPointerValue(s.FilterEnabled),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderGitlabCommunity:
		s := provider.Settings
		return &providerSettingsModel{
			FilterCondition: types.StringPointerValue(s.FilterCondition),
			FilterEnabled:   types.BoolPointerValue(s.FilterEnabled),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderGitlabEnterprise:
		s := provider.Settings
		return &providerSettingsModel{
			FilterCondition: types.StringPointerValue(s.FilterCondition),
			FilterEnabled:   types.BoolPointerValue(s.FilterEnabled),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderBeanstalk:
		s := provider.Settings
		return &providerSettingsModel{
			FilterCondition: types.StringPointerValue(s.FilterCondition),
			FilterEnabled:   types.BoolPointerValue(s.FilterEnabled),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderCodebase:
		s := provider.Settings
		return &providerSettingsModel{
			FilterCondition: types.StringPointerValue(s.FilterCondition),
			FilterEnabled:   types.BoolPointerValue(s.FilterEnabled),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderCursorOrigin:
		s := provider.Settings
		return &providerSettingsModel{
			BuildBranches:                           types.BoolPointerValue(s.BuildBranches),
			BuildPullRequestBaseBranchChanged:       types.BoolPointerValue(s.BuildPullRequestBaseBranchChanged),
			BuildPullRequestEdited:                  types.BoolPointerValue(s.BuildPullRequestEdited),
			BuildPullRequestLabelsChanged:           types.BoolPointerValue(s.BuildPullRequestLabelsChanged),
			BuildPullRequestReadyForReview:          types.BoolPointerValue(s.BuildPullRequestReadyForReview),
			BuildPullRequestReopened:                types.BoolPointerValue(s.BuildPullRequestReopened),
			BuildPullRequestReviewSubmitted:         types.BoolPointerValue(s.BuildPullRequestReviewSubmitted),
			BuildPullRequests:                       types.BoolPointerValue(s.BuildPullRequests),
			BuildTags:                               types.BoolPointerValue(s.BuildTags),
			CancelDeletedBranchBuilds:               types.BoolPointerValue(s.CancelDeletedBranchBuilds),
			FilterCondition:                         types.StringPointerValue(s.FilterCondition),
			FilterEnabled:                           types.BoolPointerValue(s.FilterEnabled),
			PublishCommitStatus:                     types.BoolPointerValue(s.PublishCommitStatus),
			SkipPullRequestBuildsForExistingCommits: types.BoolPointerValue(s.SkipPullRequestBuildsForExistingCommits),
		}
	case *RepositoryProviderSettingsFieldsProviderRepositoryProviderUnknown:
		s := provider.Settings
		return &providerSettingsModel{
			FilterCondition: types.StringPointerValue(s.FilterCondition),
			FilterEnabled:   types.BoolPointerValue(s.FilterEnabled),
		}
	default:
		return nil
	}
}

func upgradePipelineStateV0toV1(ctx context.Context, req resource.UpgradeStateRequest, resp *resource.UpgradeStateResponse) {
	type pipelineResourceModelV0 struct {
		AllowRebuilds                        types.Bool               `tfsdk:"allow_rebuilds"`
		BadgeUrl                             types.String             `tfsdk:"badge_url"`
		BranchConfiguration                  types.String             `tfsdk:"branch_configuration"`
		CancelIntermediateBuilds             types.Bool               `tfsdk:"cancel_intermediate_builds"`
		CancelIntermediateBuildsBranchFilter types.String             `tfsdk:"cancel_intermediate_builds_branch_filter"`
		ClusterId                            types.String             `tfsdk:"cluster_id"`
		DefaultBranch                        types.String             `tfsdk:"default_branch"`
		DefaultTeamId                        types.String             `tfsdk:"default_team_id"`
		DefaultTimeoutInMinutes              types.Int64              `tfsdk:"default_timeout_in_minutes"`
		Description                          types.String             `tfsdk:"description"`
		Id                                   types.String             `tfsdk:"id"`
		MaximumTimeoutInMinutes              types.Int64              `tfsdk:"maximum_timeout_in_minutes"`
		Name                                 types.String             `tfsdk:"name"`
		ProviderSettings                     []*providerSettingsModel `tfsdk:"provider_settings"`
		Repository                           types.String             `tfsdk:"repository"`
		SkipIntermediateBuilds               types.Bool               `tfsdk:"skip_intermediate_builds"`
		SkipIntermediateBuildsBranchFilter   types.String             `tfsdk:"skip_intermediate_builds_branch_filter"`
		Slug                                 types.String             `tfsdk:"slug"`
		Steps                                types.String             `tfsdk:"steps"`
		Tags                                 []types.String           `tfsdk:"tags"`
		WebhookUrl                           types.String             `tfsdk:"webhook_url"`
	}

	var priorPipelineStateData pipelineResourceModelV0

	resp.Diagnostics.Append(req.State.Get(ctx, &priorPipelineStateData)...)

	if resp.Diagnostics.HasError() {
		return
	}

	// Create a new pipelineResourceModel instance with fields from state
	upgradedPipelineStateData := pipelineResourceModel{
		AllowRebuilds:                        priorPipelineStateData.AllowRebuilds,
		BadgeUrl:                             priorPipelineStateData.BadgeUrl,
		BranchConfiguration:                  priorPipelineStateData.BranchConfiguration,
		CancelIntermediateBuilds:             priorPipelineStateData.CancelIntermediateBuilds,
		CancelIntermediateBuildsBranchFilter: priorPipelineStateData.CancelIntermediateBuildsBranchFilter,
		ClusterId:                            priorPipelineStateData.ClusterId,
		DefaultBranch:                        priorPipelineStateData.DefaultBranch,
		DefaultTeamId:                        priorPipelineStateData.DefaultTeamId,
		DefaultTimeoutInMinutes:              priorPipelineStateData.DefaultTimeoutInMinutes,
		Description:                          priorPipelineStateData.Description,
		Id:                                   priorPipelineStateData.Id,
		MaximumTimeoutInMinutes:              priorPipelineStateData.MaximumTimeoutInMinutes,
		Name:                                 priorPipelineStateData.Name,
		Repository:                           priorPipelineStateData.Repository,
		SkipIntermediateBuilds:               priorPipelineStateData.SkipIntermediateBuilds,
		SkipIntermediateBuildsBranchFilter:   priorPipelineStateData.SkipIntermediateBuildsBranchFilter,
		Slug:                                 priorPipelineStateData.Slug,
		Steps:                                priorPipelineStateData.Steps,
		Tags:                                 priorPipelineStateData.Tags,
		WebhookUrl:                           priorPipelineStateData.WebhookUrl,
	}

	// If the existing pipelines' state had ProviderSettings - set it as part of the V1 pipelineResourceModel
	if len(priorPipelineStateData.ProviderSettings) == 1 {
		upgradedPipelineStateData.ProviderSettings = priorPipelineStateData.ProviderSettings[0]
	}

	// Upgrade pipeline in state
	diags := resp.State.Set(ctx, upgradedPipelineStateData)
	resp.Diagnostics.Append(diags...)
}

func pipelineSchemaV0() schema.Schema {
	return schema.Schema{
		MarkdownDescription: heredoc.Doc(`
			This resource allows you to create and manage pipelines for repositories.

			More information on pipelines can be found in the documentation](https://buildkite.com/docs/pipelines).
		`),
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true,
			},
			"allow_rebuilds": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"cancel_intermediate_builds": schema.BoolAttribute{
				Computed: true,
				Optional: true,
			},
			"cancel_intermediate_builds_branch_filter": schema.StringAttribute{
				Computed: true,
				Optional: true,
			},
			"branch_configuration": schema.StringAttribute{
				Optional: true,
			},
			"cluster_id": schema.StringAttribute{
				Optional: true,
			},
			"default_branch": schema.StringAttribute{
				Computed: true,
				Optional: true,
			},
			"default_team_id": schema.StringAttribute{
				MarkdownDescription: "The GraphQL ID of the team to use as the default owner of the pipeline.",
				Optional:            true,
			},
			"default_timeout_in_minutes": schema.Int64Attribute{
				Computed: true,
				Optional: true,
				Default:  nil,
			},
			"maximum_timeout_in_minutes": schema.Int64Attribute{
				Computed: true,
				Optional: true,
				Default:  nil,
			},
			"description": schema.StringAttribute{
				Computed: true,
				Optional: true,
			},
			"name": schema.StringAttribute{
				Required: true,
			},
			"repository": schema.StringAttribute{
				Required: true,
			},
			"skip_intermediate_builds": schema.BoolAttribute{
				Computed: true,
				Optional: true,
			},
			"skip_intermediate_builds_branch_filter": schema.StringAttribute{
				Computed: true,
				Optional: true,
			},
			"slug": schema.StringAttribute{
				Computed: true,
			},
			"steps": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultSteps),
			},
			"tags": schema.SetAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
			},
			"webhook_url": schema.StringAttribute{
				Computed: true,
			},
			"badge_url": schema.StringAttribute{
				Computed: true,
			},
		},
		Blocks: map[string]schema.Block{
			"provider_settings": schema.ListNestedBlock{
				MarkdownDescription: "Control settings depending on the VCS provider used in `repository`.",
				Validators: []validator.List{
					listvalidator.SizeBetween(0, 1),
				},
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"trigger_mode": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_requests": schema.BoolAttribute{
							Optional: true,
							Computed: true,
						},
						"pull_request_branch_filter_enabled": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"pull_request_branch_filter_configuration": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"skip_builds_for_existing_commits": schema.BoolAttribute{
							Optional: true,
							Computed: true,
						},
						"skip_pull_request_builds_for_existing_commits": schema.BoolAttribute{
							Optional: true,
							Computed: true,
						},
						"build_pull_request_ready_for_review": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_merge_commits": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_labels_changed": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_base_branch_changed": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_forks": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"prefix_pull_request_fork_branch_names": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_branches": schema.BoolAttribute{
							Optional: true,
							Computed: true,
						},
						"build_issues": schema.BoolAttribute{
							Optional: true,
							Computed: true,
						},
						"build_tags": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"cancel_deleted_branch_builds": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"filter_enabled": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"filter_condition": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"publish_commit_status": schema.BoolAttribute{
							Optional: true,
							Computed: true,
						},
						"publish_blocked_as_pending": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"publish_commit_status_per_step": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"use_step_key_as_commit_status": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"separate_pull_request_statuses": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"ignore_default_branch_pull_requests": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_merge_group_checks_requested": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"cancel_when_merge_group_destroyed": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"use_merge_group_base_commit_for_git_diff_base": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_issue_comment_created": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"issue_comment_command_word": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"issue_comment_match_mode": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_review_comment_created": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"review_comment_command_word": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"review_comment_match_mode": schema.StringAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_dequeued": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_reopened": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_stacks": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"github_workflow_access_tokens_enabled": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"skip_builds_for_closed_pull_requests": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"prevent_custom_statuses_from_using_buildkite_prefix": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_check_run_completed": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_create_event": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_deployment_status_created": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_converted_to_draft": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_edited": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_review_requested": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_review_dismissed": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_pull_request_review_submitted": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_release_created": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_release_published": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
						"build_release_released": schema.BoolAttribute{
							Computed: true,
							Optional: true,
						},
					},
				},
			},
		},
	}
}

// branchFilterValidator rejects conditional expression syntax in branch filter fields
// Branch filters only support glob patterns (e.g., "!main", "feature/*")
// For conditional expressions, users should use filter_condition instead
type branchFilterValidator struct{}

func (v branchFilterValidator) Description(ctx context.Context) string {
	return "rejects conditional expression syntax in branch filter fields"
}

func (v branchFilterValidator) MarkdownDescription(ctx context.Context) string {
	return "Branch filter fields only support glob patterns. Use filter_condition for conditional expressions."
}

func (v branchFilterValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Skip validation if value is null or unknown
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	value := req.ConfigValue.ValueString()

	// Skip empty strings
	if value == "" {
		return
	}

	// Check for conditional expression syntax
	// These indicate the user is trying to use filter_condition syntax in a branch filter field
	conditionalPatterns := []struct {
		pattern *regexp.Regexp
		hint    string
	}{
		{regexp.MustCompile(`build\.`), "variable references (e.g., build.branch)"},
		{regexp.MustCompile(`pipeline\.`), "variable references (e.g., pipeline.slug)"},
		{regexp.MustCompile(`organization\.`), "variable references (e.g., organization.slug)"},
		{regexp.MustCompile(`env\(`), "env() function calls"},
		{regexp.MustCompile(`(==|!=|=~|!~)`), "comparison operators (==, !=, =~, !~)"},
		{regexp.MustCompile(`(&&|\|\|)`), "logical operators (&& or ||)"},
	}

	for _, cp := range conditionalPatterns {
		if cp.pattern.MatchString(value) {
			resp.Diagnostics.AddAttributeError(
				req.Path,
				"Invalid branch filter pattern",
				fmt.Sprintf(
					"Branch filter fields only support glob patterns (e.g., '!main', 'feature/*'). "+
						"Your value contains %s, which is conditional expression syntax. "+
						"See: https://buildkite.com/docs/pipelines/configure/workflows/branch-configuration",
					cp.hint,
				),
			)
			return
		}
	}
}

// filterConditionValidator validates conditional expression syntax in filter_condition
// This provides early client-side validation before the API validates it
type filterConditionValidator struct{}

func (v filterConditionValidator) Description(ctx context.Context) string {
	return "validates regex pattern syntax in filter_condition"
}

func (v filterConditionValidator) MarkdownDescription(ctx context.Context) string {
	return "Validates that regex patterns used with =~ or !~ operators are properly wrapped in forward slashes"
}

func (v filterConditionValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	// Skip validation if value is null or unknown
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	value := req.ConfigValue.ValueString()

	// Skip empty strings
	if value == "" {
		return
	}

	// Check for regex operators
	hasRegexMatch := regexp.MustCompile(`=~`).MatchString(value)
	hasRegexNotMatch := regexp.MustCompile(`!~`).MatchString(value)

	if !hasRegexMatch && !hasRegexNotMatch {
		// No regex operators found, skip validation
		return
	}

	// Extract the pattern after the operator and validate it's wrapped in forward slashes
	// Pattern should be: something =~ /pattern/ or something !~ /pattern/
	regexPattern := regexp.MustCompile(`[!=]~\s*([^/\s]\S*)`)
	matches := regexPattern.FindStringSubmatch(value)

	if len(matches) > 1 {
		// Found a pattern that's not starting with /
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid regex pattern syntax",
			"When using regex operators (=~ or !~), the pattern must be wrapped in forward slashes. "+
				"For example: 'build.branch !~ /foo/' instead of 'build.branch !~ foo'. "+
				"See: https://buildkite.com/docs/pipelines/conditionals",
		)
		return
	}

	// Validate that if we have a forward slash, it's properly closed
	slashPattern := regexp.MustCompile(`[!=]~\s*/([^/]*?)(?:/|$)`)
	slashMatches := slashPattern.FindStringSubmatch(value)
	if len(slashMatches) > 0 {
		// Check if the pattern is properly closed with /
		if !regexp.MustCompile(`[!=]~\s*/[^/]+/`).MatchString(value) {
			resp.Diagnostics.AddAttributeError(
				req.Path,
				"Invalid regex pattern syntax",
				"Regex pattern must be wrapped in forward slashes. For example: 'build.branch !~ /foo/'. "+
					"See: https://buildkite.com/docs/pipelines/conditionals",
			)
		}
	}
}
