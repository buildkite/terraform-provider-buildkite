package buildkite

import (
	"context"
	"time"

	"github.com/MakeNowJust/heredoc"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// signedPipelineStepsResource signs during apply and keeps the signed YAML in state, so plans
// need no signing access and unchanged inputs keep their signature. It has no remote object.
type signedPipelineStepsResource struct {
	client *Client
}

type signedPipelineStepsResourceModel struct {
	UnsignedSteps types.String `tfsdk:"unsigned_steps"`
	Repository    types.String `tfsdk:"repository"`
	JWKSFile      types.String `tfsdk:"jwks_file"`
	JWKSKeyID     types.String `tfsdk:"jwks_key_id"`
	AWSKMSKey     types.String `tfsdk:"aws_kms_key"`
	GCPKMSKey     types.String `tfsdk:"gcp_kms_key"`
	Steps         types.String `tfsdk:"steps"`
}

var (
	_ resource.ResourceWithConfigure        = &signedPipelineStepsResource{}
	_ resource.ResourceWithConfigValidators = &signedPipelineStepsResource{}
	_ resource.ResourceWithValidateConfig   = &signedPipelineStepsResource{}
)

func newSignedPipelineStepsResource() resource.Resource {
	return &signedPipelineStepsResource{}
}

func (s *signedPipelineStepsResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_signed_pipeline_steps"
}

func (s *signedPipelineStepsResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData != nil {
		s.client = req.ProviderData.(*Client)
	}
}

func (s *signedPipelineStepsResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: heredoc.Docf(
			`
				Signs pipeline steps with an AWS KMS, Google Cloud KMS, or JWKS file key during
				apply, and keeps the signed steps in Terraform state. Configure exactly one of %s,
				%s, or %s, then pass %s to a %s resource.

				Unlike the %s data source, this resource never signs during plan or refresh, so
				plans need no signing permissions, and unchanged inputs keep their signature
				instead of showing a diff on every plan. Signing happens again only when
				%s, %s, or the key attributes change. While a change is planned, the pipeline's
				%s shows as known after apply, so review the %s change on this resource.

				An AWS KMS alias pointed at a new key, or a JWKS file whose contents changed at
				the same path, doesn't change the configuration. To sign again with the new key,
				run %s before agents stop accepting the old key. To make this part of your
				configuration, keep a key version in a %s resource, add
				%s to this resource, and change the version when you rotate.
				%s only accepts resource references, so it can't watch the key file directly.

				To switch from the data source, change %s to %s and remove %s from references.
				The resource has no %s attribute, so inline keys never reach Terraform state. If
				you used it, sign with %s or %s instead, or write the key set to a file and use
				%s. The first apply signs the steps again, so the pipeline updates once. After
				that, plans stay clean.

				See the Buildkite [documentation](https://buildkite.com/docs/agent/self-hosted/security/signed-pipelines)
				for more info about signed pipelines.
			`,
			"`aws_kms_key`", "`gcp_kms_key`", "`jwks_file`",
			"`steps`", "`buildkite_pipeline`",
			"`buildkite_signed_pipeline_steps`",
			"`unsigned_steps`", "`repository`",
			"`steps`", "`unsigned_steps`",
			"`terraform apply -replace=buildkite_signed_pipeline_steps.NAME`",
			"`terraform_data`",
			"`lifecycle { replace_triggered_by = [terraform_data.signing_key] }`",
			"`replace_triggered_by`",
			"`data`", "`resource`", "`data.`",
			"`jwks`",
			"`aws_kms_key`", "`gcp_kms_key`",
			"`jwks_file`",
		),
		Attributes: map[string]schema.Attribute{
			"unsigned_steps": schema.StringAttribute{
				MarkdownDescription: "The steps to sign in YAML format. Environment interpolations such as `$SOME_VARIABLE` aren't allowed.",
				Required:            true,
			},
			"repository": schema.StringAttribute{
				MarkdownDescription: "The repository that will be checked out in a build of the pipeline.",
				Required:            true,
			},
			"aws_kms_key": schema.StringAttribute{
				MarkdownDescription: heredoc.Doc(`
					The ID, ARN, or alias of an AWS KMS ` + "`ECC_NIST_P256`" + ` or ` + "`ECC_NIST_P384`" + ` key with
					` + "`SIGN_VERIFY`" + ` usage. Terraform uses the AWS SDK's own default credentials and
					region, not a ` + "`provider \"aws\"`" + ` block, and needs ` + "`kms:GetPublicKey`" + ` and
					` + "`kms:Sign`" + ` during apply only. ` + "`ECC_NIST_P384`" + ` keys require
					` + "`buildkite-agent`" + ` 4.15.0 or later.
				`),
				Optional:   true,
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"gcp_kms_key": schema.StringAttribute{
				MarkdownDescription: heredoc.Doc(`
					The full Google Cloud KMS signing key version name
					(` + "`projects/PROJECT/locations/LOCATION/keyRings/RING/cryptoKeys/KEY/cryptoKeyVersions/VERSION`" + `).
					Terraform uses Application Default Credentials, and needs
					` + "`cloudkms.cryptoKeyVersions.viewPublicKey`" + ` and
					` + "`cloudkms.cryptoKeyVersions.useToSign`" + ` during apply only. Requires
					` + "`buildkite-agent`" + ` 3.121.0 or later; agents older than 3.136.0 verify only
					` + "`EC_SIGN_P256_SHA256`" + ` keys.
				`),
				Optional: true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					stringvalidator.RegexMatches(
						gcpKMSKeyVersionNamePattern,
						"must be a full key version resource name: projects/PROJECT/locations/LOCATION/keyRings/RING/cryptoKeys/KEY/cryptoKeyVersions/VERSION",
					),
				},
			},
			"jwks_file": schema.StringAttribute{
				MarkdownDescription: heredoc.Doc(`
					The path to a file containing the JSON Web Key Set (JWKS) to use for signing.
					Terraform reads it during apply only. If ` + "`jwks_key_id`" + ` is not set, the set
					must contain exactly one key.

					~> **Security Notice** The private key is stored *unencrypted* on the system
					running Terraform. You are responsible for securing it there.
				`),
				Optional:   true,
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"jwks_key_id": schema.StringAttribute{
				MarkdownDescription: "The ID of the key in the JWKS file to use for signing. Only valid with `jwks_file`.",
				Optional:            true,
				Validators:          []validator.String{stringvalidator.AlsoRequires(path.MatchRoot("jwks_file"))},
			},
			"steps": schema.StringAttribute{
				MarkdownDescription: "The signed steps in YAML format.",
				Computed:            true,
			},
		},
	}
}

// ConfigValidators reject an invalid key choice once the values involved are known. Terraform
// validates again during apply, when every value is known.
func (s *signedPipelineStepsResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.ExactlyOneOf(path.MatchRoot("aws_kms_key"), path.MatchRoot("gcp_kms_key"), path.MatchRoot("jwks_file")),
	}
}

// ValidateConfig runs during validate and plan, so it must not touch the key.
func (s *signedPipelineStepsResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var data signedPipelineStepsResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if !data.UnsignedSteps.IsUnknown() && !data.UnsignedSteps.IsNull() {
		parseUnsignedPipeline(data.UnsignedSteps.ValueString(), &resp.Diagnostics)
	}
}

func (s *signedPipelineStepsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	s.sign(ctx, req.Plan, s.client.createTimeout, &resp.State, &resp.Diagnostics)
}

func (s *signedPipelineStepsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	s.sign(ctx, req.Plan, s.client.updateTimeout, &resp.State, &resp.Diagnostics)
}

// Read leaves state untouched: the signed steps exist only in Terraform state, and
// re-signing here would need signing access during plan.
func (s *signedPipelineStepsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
}

func (s *signedPipelineStepsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
}

func (s *signedPipelineStepsResource) sign(
	ctx context.Context,
	plan tfsdk.Plan,
	kmsTimeout func(context.Context) (time.Duration, diag.Diagnostics),
	state *tfsdk.State,
	diags *diag.Diagnostics,
) {
	var data signedPipelineStepsResourceModel
	diags.Append(plan.Get(ctx, &data)...)
	if diags.HasError() {
		return
	}

	data.Steps = types.StringValue(signPipelineSteps(ctx, pipelineSigningConfig{
		UnsignedSteps: data.UnsignedSteps.ValueString(),
		Repository:    data.Repository.ValueString(),
		JWKS:          types.StringNull(),
		JWKSFile:      data.JWKSFile,
		JWKSKeyID:     data.JWKSKeyID,
		AWSKMSKey:     data.AWSKMSKey,
		GCPKMSKey:     data.GCPKMSKey,
	}, kmsTimeout, nil, diags))
	if diags.HasError() {
		return
	}
	diags.Append(state.Set(ctx, &data)...)
}
