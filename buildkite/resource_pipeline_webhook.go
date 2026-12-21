package buildkite

import (
	"context"
	"errors"
	"fmt"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resource_schema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
)

type pipelineWebhook struct {
	client *Client
}

type pipelineWebhookResourceModel struct {
	Id         types.String `tfsdk:"id"`
	PipelineId types.String `tfsdk:"pipeline_id"`
	Repository types.String `tfsdk:"repository"`
	WebhookUrl types.String `tfsdk:"webhook_url"`
}

func newPipelineWebhookResource() resource.Resource {
	return &pipelineWebhook{}
}

func (pw *pipelineWebhook) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pipeline_webhook"
}

func (pw *pipelineWebhook) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	pw.client = req.ProviderData.(*Client)
}

func (pw *pipelineWebhook) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = resource_schema.Schema{
		MarkdownDescription: heredoc.Doc(`
			This resource manages a webhook for a Buildkite pipeline's source repository.

			The webhook enables automatic build triggering when changes are pushed to the repository.
			Only one webhook can exist per pipeline - if a webhook already exists, it will be adopted into state.

			Only supported for GitHub and GitHub Enterprise repositories connected via a
			[GitHub App](https://buildkite.com/docs/pipelines/source-control/github#connect-your-buildkite-account-to-github-using-the-github-app).

			~> The ` + "`repository`" + ` attribute must match the pipeline's configured repository URL.
			Use ` + "`repository = buildkite_pipeline.<name>.repository`" + ` to keep them in sync.
		`),
		Attributes: map[string]resource_schema.Attribute{
			"id": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The ID of the webhook.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"pipeline_id": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The GraphQL ID of the pipeline.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"repository": resource_schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "The repository URL the webhook is configured for. The webhook will be replaced when this value changes.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"webhook_url": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The Buildkite webhook URL that receives events from the repository.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (pw *pipelineWebhook) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pipelineWebhookResourceModel

	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := pw.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// A lookup changes nothing, so it takes the plain timeout rather than mutationContext.
	lookupCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()

	pipelineResp, err := getPipelineWebhook(lookupCtx, pw.client.genqlient, plan.PipelineId.ValueString())
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to read pipeline",
			fmt.Sprintf("Unable to read pipeline to validate repository URL: %s", err.Error()),
		)
		return
	}
	pipeline, ok := pipelineResp.GetNode().(*getPipelineWebhookNodePipeline)
	if !ok || pipeline == nil {
		resp.Diagnostics.AddError(
			"Pipeline not found",
			fmt.Sprintf("Pipeline %s not found", plan.PipelineId.ValueString()),
		)
		return
	}
	if pipeline.Repository.Url != plan.Repository.ValueString() {
		resp.Diagnostics.AddError(
			"Repository URL mismatch",
			fmt.Sprintf(
				"The repository %q does not match the pipeline's repository %q. "+
					"Use repository = buildkite_pipeline.<name>.repository to keep them in sync.",
				plan.Repository.ValueString(), pipeline.Repository.Url,
			),
		)
		return
	}

	var created *createPipelineWebhookResponse
	err = retryMutation(ctx, timeouts, func(ctx context.Context) *retry.RetryError {
		var err error
		created, err = createPipelineWebhook(ctx, pw.client.genqlient, plan.PipelineId.ValueString())
		return retryContextError(err)
	})
	if err != nil && !gqlErrorContains(err, "A webhook already exists for this repository") {
		resp.Diagnostics.AddError(
			"Unable to create pipeline webhook",
			fmt.Sprintf("Unable to create pipeline webhook: %s", err.Error()),
		)
		return
	}

	state := pipelineWebhookResourceModel{PipelineId: plan.PipelineId, Repository: plan.Repository}
	// Delete needs only the pipeline and validated repository. Never taint a pre-existing
	// webhook if adoption fails: Terraform would delete it on the next apply.
	newWebhook := err == nil
	defer func() {
		if newWebhook || !resp.Diagnostics.HasError() {
			resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
		}
	}()
	if newWebhook {
		webhook := created.PipelineCreateWebhook.Webhook
		if webhook != nil && webhook.GetExternalId() != "" {
			state.Id = types.StringValue(webhook.GetExternalId())
			state.Repository = types.StringValue(created.PipelineCreateWebhook.Pipeline.Repository.Url)
			state.WebhookUrl = types.StringValue(webhook.GetUrl())
			return
		}
	}

	// The same lookup recovers an incomplete create response and adopts an existing webhook.
	readCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()
	readResp, err := getPipelineWebhook(readCtx, pw.client.genqlient, plan.PipelineId.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read pipeline webhook", err.Error())
		return
	}
	pipeline, _ = readResp.GetNode().(*getPipelineWebhookNodePipeline)
	info, err := extractWebhookFromPipeline(pipeline)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read pipeline webhook", err.Error())
		return
	}
	if info.Repository != plan.Repository.ValueString() {
		resp.Diagnostics.AddError("Repository URL mismatch", "The pipeline repository changed while reading the webhook.")
		return
	}
	state.Id = types.StringValue(info.ExternalId)
	state.WebhookUrl = types.StringValue(info.Url)
}

func (pw *pipelineWebhook) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state pipelineWebhookResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeouts, diags := pw.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeouts)
	defer cancel()

	var apiResponse *getPipelineWebhookResponse
	err := retry.RetryContext(requestCtx, timeouts, func() *retry.RetryError {
		var err error
		apiResponse, err = getPipelineWebhook(requestCtx, pw.client.genqlient, state.PipelineId.ValueString())
		return retryContextError(err)
	})
	if err != nil {
		if isResourceNotFoundError(err) {
			resp.Diagnostics.AddWarning(
				"Pipeline webhook not found",
				"Removing pipeline webhook from state...",
			)
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Unable to read pipeline webhook",
			fmt.Sprintf("Unable to read pipeline webhook: %s", err.Error()),
		)
		return
	}

	pipeline, ok := apiResponse.GetNode().(*getPipelineWebhookNodePipeline)
	if !ok || pipeline == nil {
		resp.Diagnostics.AddWarning(
			"Pipeline not found",
			"Removing pipeline webhook from state...",
		)
		resp.State.RemoveResource(ctx)
		return
	}

	info, err := extractWebhookFromPipeline(pipeline)
	if err != nil {
		if errors.Is(err, ErrNoWebhook) {
			resp.Diagnostics.AddWarning(
				"Pipeline webhook not found",
				"Removing pipeline webhook from state...",
			)
			resp.State.RemoveResource(ctx)
			return
		}
		if errors.Is(err, ErrProviderUnknown) {
			resp.Diagnostics.AddWarning(
				"Pipeline repository provider changed",
				fmt.Sprintf("%s. Removing pipeline webhook from state...", err.Error()),
			)
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(
			"Unable to read pipeline webhook",
			fmt.Sprintf("Unable to read pipeline webhook: %s", err.Error()),
		)
		return
	}

	state.Id = types.StringValue(info.ExternalId)
	state.Repository = types.StringValue(info.Repository)
	state.WebhookUrl = types.StringValue(info.Url)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (pw *pipelineWebhook) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Webhooks have no mutable attributes, so update is a no-op
	var state pipelineWebhookResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (pw *pipelineWebhook) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state pipelineWebhookResourceModel

	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := pw.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		repository := state.Repository.ValueString()
		_, err := deletePipelineWebhook(ctx, pw.client.genqlient, state.PipelineId.ValueString(), &repository)
		if err != nil && isResourceNotFoundError(err) {
			return nil
		}
		return retryContextError(err)
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Unable to delete pipeline webhook",
			fmt.Sprintf("Unable to delete pipeline webhook: %s", err.Error()),
		)
		return
	}
}

func (pw *pipelineWebhook) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("pipeline_id"), req, resp)
}

// webhookInfo holds the extracted webhook information from a pipeline
type webhookInfo struct {
	ExternalId string
	Url        string
	Repository string
}

// repositoryProviderDisplayName returns a human-readable name for a repository provider typename.
func repositoryProviderDisplayName(typename string) string {
	switch typename {
	case "RepositoryProviderGithub":
		return "GitHub"
	case "RepositoryProviderGithubEnterprise":
		return "GitHub Enterprise"
	case "RepositoryProviderGitlab":
		return "GitLab"
	case "RepositoryProviderGitlabCommunity":
		return "GitLab Community"
	case "RepositoryProviderGitlabEnterprise":
		return "GitLab Enterprise"
	case "RepositoryProviderBitbucket":
		return "Bitbucket"
	case "RepositoryProviderBitbucketServer":
		return "Bitbucket Server"
	case "RepositoryProviderBeanstalk":
		return "Beanstalk"
	case "RepositoryProviderCodebase":
		return "Codebase"
	case "RepositoryProviderUnknown":
		return "Unknown"
	default:
		return typename
	}
}

// ErrNoWebhook is returned when a pipeline has no webhook configured.
var ErrNoWebhook = errors.New("no webhook configured")

// ErrProviderUnknown is returned when a pipeline's repository provider does not support webhooks.
var ErrProviderUnknown = errors.New("unsupported repository provider")

// extractWebhookFromPipeline extracts webhook information from a pipeline response.
// Returns ErrNoWebhook if no webhook exists, or an error if the provider is unsupported.
func extractWebhookFromPipeline(pipeline *getPipelineWebhookNodePipeline) (*webhookInfo, error) {
	if pipeline == nil {
		return nil, ErrNoWebhook
	}

	repositoryUrl := pipeline.Repository.Url
	provider := pipeline.Repository.Provider

	switch p := provider.(type) {
	case *getPipelineWebhookNodePipelineRepositoryProviderRepositoryProviderGithub:
		webhook := p.Webhook
		if webhook.GetExternalId() == "" {
			return nil, ErrNoWebhook
		}
		return &webhookInfo{
			ExternalId: webhook.GetExternalId(),
			Url:        webhook.GetUrl(),
			Repository: repositoryUrl,
		}, nil
	case *getPipelineWebhookNodePipelineRepositoryProviderRepositoryProviderGithubEnterprise:
		webhook := p.Webhook
		if webhook.GetExternalId() == "" {
			return nil, ErrNoWebhook
		}
		return &webhookInfo{
			ExternalId: webhook.GetExternalId(),
			Url:        webhook.GetUrl(),
			Repository: repositoryUrl,
		}, nil
	default:
		providerName := "unknown"
		if provider != nil {
			providerName = repositoryProviderDisplayName(provider.GetTypename())
		}
		return nil, fmt.Errorf("%w: webhooks are not supported for repository provider %s", ErrProviderUnknown, providerName)
	}
}
