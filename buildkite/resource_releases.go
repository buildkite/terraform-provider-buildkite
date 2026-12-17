package buildkite

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Deployables and Resources share the same UUID-addressed archive lifecycle. Only
// their create payloads and the Resource's labels and Deployable binding differ.
type releasesResource struct {
	client *Client
	kind   string
	route  string
}

func newDeployableResource() resource.Resource {
	return &releasesResource{kind: "deployable", route: "deployables"}
}

func newReleaseResourceResource() resource.Resource {
	return &releasesResource{kind: "release_resource", route: "releases/resources"}
}

type releasesRegistration struct {
	UUID       string            `json:"id"`
	ID         string            `json:"graphql_id"`
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	ArchivedAt *string           `json:"archived_at"`
	Labels     map[string]string `json:"labels"`
	Deployable struct {
		UUID string `json:"id"`
	} `json:"deployable"`
}

type releasesResourceData struct {
	UUID           types.String
	Name           types.String
	Type           types.String
	AllowRestore   types.Bool
	Labels         types.Map
	DeployableUUID types.String
}

func (r *releasesResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.kind
}

func (r *releasesResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData != nil {
		r.client = req.ProviderData.(*Client)
	}
}

func (r *releasesResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The GraphQL ID of the registration.",
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"uuid": schema.StringAttribute{
			Computed:            true,
			MarkdownDescription: "The UUID of the registration, used for import.",
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"name": schema.StringAttribute{
			Required:            true,
			MarkdownDescription: "The registration name. Unique within the organization, including archived registrations. Renamed in place.",
			Validators: []validator.String{
				stringvalidator.LengthBetween(1, 253),
				stringvalidator.RegexMatches(regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`), "must contain lowercase letters, digits, dots or hyphens and start and end with a letter or digit"),
				stringvalidator.NoneOf("by-id", "by-uuid"),
			},
		},
		"allow_unarchive_on_create": schema.BoolAttribute{
			Optional:            true,
			Computed:            true,
			Default:             booldefault.StaticBool(false),
			MarkdownDescription: "Allow create to restore an archived registration with the same name, retaining its UUID and history. Defaults to `false`. Never adopts an active registration. This flag has no effect on updates or refresh.",
		},
	}
	description := ""
	lifecycle := "Destroy archives the registration, preserving history and reserving its name. Create rejects existing active or archived names by default. " +
		"For manual recovery, unarchive the registration and import its UUID, or set `allow_unarchive_on_create = true` to restore a matching archived registration. " +
		"Refresh treats an archived registration as absent; it never unarchives during read."
	switch r.kind {
	case "deployable":
		description = "Manages a Releases Deployable registration, not build job artifacts or Version publications. " +
			"Provider 1.49.0 called this resource `buildkite_deployment_artifact`. To keep an existing registration, rename the resource and add a `moved` block from `buildkite_deployment_artifact.<name>` to `buildkite_deployable.<name>`."
		attrs["type"] = schema.StringAttribute{
			Required: true,
			MarkdownDescription: "What kind of content the Deployable holds, which decides how its Versions are identified. " +
				"`oci_image` is for container images, identified by digest. `generic` is for anything else, such as Helm charts and frontend bundles, identified by a value derived from the content. " +
				"Changing the type requires replacement.",
			Validators: []validator.String{stringvalidator.OneOf("generic", "oci_image")},
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplaceIf(
				func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
					// State from before provider support for types has none until it is refreshed.
					resp.RequiresReplace = !req.StateValue.IsNull()
				},
				"Changing the type requires replacement.", "Changing the type requires replacement.",
			)},
		}
		restore := attrs["allow_unarchive_on_create"].(schema.BoolAttribute)
		restore.MarkdownDescription = "Allow create to restore an archived registration with the same name and type, retaining its UUID and history. Defaults to `false`. Never adopts an active registration. This flag has no effect on updates or refresh."
		attrs["allow_unarchive_on_create"] = restore
		lifecycle += " A type change requires replacement, which conflicts with the reserved name; choose a different name too."
	case "release_resource":
		description = "Manages a Releases Resource: a named registration of something that gets deployed, such as one service in one environment, with labels and an immutable Deployable binding. " +
			"No deployment or observed version state is managed."
		attrs["labels"] = schema.MapAttribute{
			Optional:            true,
			Computed:            true,
			ElementType:         types.StringType,
			Default:             mapdefault.StaticValue(types.MapValueMust(types.StringType, map[string]attr.Value{})),
			MarkdownDescription: "The Resource's complete label map. Omitted labels default to `{}`. Updates replace the entire map; removing a key removes it remotely. At most 100 entries, with keys up to 64 UTF-8 bytes and values up to 256 UTF-8 bytes.",
		}
		attrs["deployable_uuid"] = schema.StringAttribute{
			Required:            true,
			MarkdownDescription: "The UUID of the Deployable. Changing this binding requires replacement.",
			Validators: []validator.String{
				stringvalidator.RegexMatches(regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`), "must be a UUID, not a GraphQL ID"),
			},
			PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		}
		restore := attrs["allow_unarchive_on_create"].(schema.BoolAttribute)
		restore.MarkdownDescription = "Allow create to restore an archived registration with the same name and matching Deployable binding, retaining its UUID and history. Defaults to `false`. Never adopts an active registration. This flag has no effect on updates or refresh."
		attrs["allow_unarchive_on_create"] = restore
		lifecycle += " A Deployable binding change requires replacement, which can conflict with the reserved name; choose a different name or manage recovery explicitly. " +
			"The provider never renames an existing registration to force replacement."
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "~> **Preview:** Buildkite Releases is a preview feature and is not yet generally available.\n\n" +
			description + "\n\n" + lifecycle,
		Attributes: attrs,
	}
}

// MoveState lets a moved block turn buildkite_deployment_artifact, from provider
// 1.49.0, into buildkite_deployable without recreating it. Their schemas differ only by type,
// which the refresh after the move fills in.
func (r *releasesResource) MoveState(ctx context.Context) []resource.StateMover {
	if r.kind != "deployable" {
		return nil
	}
	var current resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &current)
	return []resource.StateMover{{
		SourceSchema: &current.Schema,
		StateMover: func(ctx context.Context, req resource.MoveStateRequest, resp *resource.MoveStateResponse) {
			if req.SourceTypeName != "buildkite_deployment_artifact" || !strings.HasSuffix(req.SourceProviderAddress, "buildkite/buildkite") {
				return
			}
			resp.TargetState.Raw = req.SourceState.Raw
		},
	}}
}

// Attribute access keeps one lifecycle for both schemas without exposing irrelevant
// fields (such as labels on a Deployable) in the Terraform configuration.
type releasesAttributeReader interface {
	GetAttribute(context.Context, path.Path, interface{}) diag.Diagnostics
}

func (r *releasesResource) data(ctx context.Context, reader releasesAttributeReader) (releasesResourceData, diag.Diagnostics) {
	var data releasesResourceData
	var diags diag.Diagnostics
	fields := map[string]interface{}{
		"uuid":                      &data.UUID,
		"name":                      &data.Name,
		"allow_unarchive_on_create": &data.AllowRestore,
	}
	if r.kind == "deployable" {
		fields["type"] = &data.Type
	}
	if r.kind == "release_resource" {
		fields["labels"] = &data.Labels
		fields["deployable_uuid"] = &data.DeployableUUID
	}
	for name, value := range fields {
		diags.Append(reader.GetAttribute(ctx, path.Root(name), value)...)
	}
	return data, diags
}

func (r *releasesResource) setState(ctx context.Context, state *tfsdk.State, data releasesResourceData, remote releasesRegistration) diag.Diagnostics {
	var diags diag.Diagnostics
	fields := map[string]interface{}{
		"id":                        remote.ID,
		"uuid":                      remote.UUID,
		"name":                      remote.Name,
		"allow_unarchive_on_create": data.AllowRestore.ValueBool(),
	}
	if r.kind == "deployable" {
		fields["type"] = remote.Type
	}
	if r.kind == "release_resource" {
		if remote.Labels == nil {
			remote.Labels = map[string]string{}
		}
		fields["labels"] = remote.Labels
		fields["deployable_uuid"] = releasesUUIDValue(data.DeployableUUID, remote.Deployable.UUID)
	}
	for name, value := range fields {
		diags.Append(state.SetAttribute(ctx, path.Root(name), value)...)
	}
	return diags
}

// Preserve configured UUID casing when the API returns the same binding in its
// canonical lowercase form. Import and genuinely different bindings use the API value.
func releasesUUIDValue(current types.String, remote string) types.String {
	if strings.EqualFold(current.ValueString(), remote) {
		return current
	}
	return types.StringValue(remote)
}

func (r *releasesResource) basePath() string {
	return fmt.Sprintf("/v2/organizations/%s/%s", url.PathEscape(r.client.organization), r.route)
}

func (r *releasesResource) idPath(uuid string) string {
	return r.basePath() + "/by-id/" + url.PathEscape(uuid)
}

func (r *releasesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	data, diags := r.data(ctx, req.Plan)
	resp.Diagnostics.Append(diags...)
	timeout, diags := r.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	body := map[string]interface{}{"name": data.Name.ValueString()}
	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.kind == "deployable" {
		body["type"] = data.Type.ValueString()
	}
	if r.kind == "release_resource" {
		body["deployable"] = map[string]string{"id": data.DeployableUUID.ValueString()}
		var labels map[string]string
		resp.Diagnostics.Append(data.Labels.ElementsAs(ctx, &labels, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		body["labels"] = labels
	}

	var remote releasesRegistration
	if data.AllowRestore.ValueBool() {
		lookup := r.basePath() + "/" + url.PathEscape(body["name"].(string))
		err := r.client.makeRequest(lookupCtx, http.MethodGet, lookup, nil, &remote)
		if err == nil {
			if remote.ArchivedAt == nil {
				resp.Diagnostics.AddError("Registration already exists", "The registration is active. Import its UUID to manage it; allow_unarchive_on_create never adopts active registrations.")
				return
			}
			if r.kind == "release_resource" && !strings.EqualFold(remote.Deployable.UUID, data.DeployableUUID.ValueString()) {
				resp.Diagnostics.AddError("Archived registration binding mismatch", "The archived registration's immutable Deployable binding does not match the configuration. It has not been restored.")
				return
			}
			if r.kind == "deployable" && remote.Type != data.Type.ValueString() {
				resp.Diagnostics.AddError("Archived registration type mismatch", fmt.Sprintf("The archived registration's type is %q, which can't be changed to %q. It has not been restored.", remote.Type, data.Type.ValueString()))
				return
			}
			requestCtx, done := mutationContext(ctx, timeout)
			err = r.client.makeRequest(requestCtx, http.MethodPost, r.idPath(remote.UUID)+"/unarchive", map[string]interface{}{}, &remote)
			done()
			if err != nil {
				resp.Diagnostics.AddError("Unable to restore registration", err.Error())
				return
			}
			// Record the restored identity before updating labels, so a failed PATCH
			// does not lose the restored registration from state.
			resp.Diagnostics.Append(r.setState(ctx, &resp.State, data, remote)...)
			if r.kind == "release_resource" {
				var updated releasesRegistration
				requestCtx, done = mutationContext(ctx, timeout)
				err = r.client.makeRequest(requestCtx, http.MethodPatch, r.idPath(remote.UUID), map[string]interface{}{"labels": body["labels"]}, &updated)
				done()
				if err != nil {
					resp.Diagnostics.AddError("Unable to update restored Resource labels", err.Error())
					return
				}
				resp.Diagnostics.Append(r.setState(ctx, &resp.State, data, updated)...)
			}
			return
		}
		if !isAPIStatus(err, http.StatusNotFound) {
			resp.Diagnostics.AddError("Unable to look up registration for restore", err.Error())
			return
		}
	}

	requestCtx, done := mutationContext(ctx, timeout)
	defer done()
	err := r.client.makeRequest(requestCtx, http.MethodPost, r.basePath(), body, &remote)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create registration", fmt.Sprintf("%s. Existing active and archived names are not adopted. To recover an existing registration, unarchive it through the API if necessary, then import its UUID; or explicitly enable allow_unarchive_on_create for a matching archived registration.", err))
		return
	}
	resp.Diagnostics.Append(r.setState(ctx, &resp.State, data, remote)...)
}

func (r *releasesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	data, diags := r.data(ctx, req.State)
	resp.Diagnostics.Append(diags...)
	timeout, diags := r.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var remote releasesRegistration
	err := r.client.makeRequest(requestCtx, http.MethodGet, r.idPath(data.UUID.ValueString()), nil, &remote)
	if isAPIStatus(err, http.StatusNotFound) || (err == nil && remote.ArchivedAt != nil) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Unable to read registration", err.Error())
		return
	}
	resp.Diagnostics.Append(r.setState(ctx, &resp.State, data, remote)...)
}

func (r *releasesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	data, diags := r.data(ctx, req.Plan)
	resp.Diagnostics.Append(diags...)
	state, diags := r.data(ctx, req.State)
	resp.Diagnostics.Append(diags...)
	timeout, diags := r.client.updateTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	if r.kind == "deployable" && state.Type.IsNull() {
		// The plan let this through without knowing the Deployable's type, so check it before recording it.
		requestCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var current releasesRegistration
		if err := r.client.makeRequest(requestCtx, http.MethodGet, r.idPath(data.UUID.ValueString()), nil, &current); err != nil {
			resp.Diagnostics.AddError("Unable to read registration", err.Error())
			return
		}
		if current.Type != data.Type.ValueString() {
			resp.Diagnostics.AddError("Deployable type mismatch", fmt.Sprintf("The Deployable's type is %q, which can't be changed to %q. Set type to %q to keep it, or plan with refresh to replace it under a new name.", current.Type, data.Type.ValueString(), current.Type))
			return
		}
	}
	body := map[string]interface{}{}
	if !data.Name.Equal(state.Name) {
		body["name"] = data.Name.ValueString()
	}
	if r.kind == "release_resource" && !data.Labels.Equal(state.Labels) {
		var labels map[string]string
		resp.Diagnostics.Append(data.Labels.ElementsAs(ctx, &labels, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
		body["labels"] = labels
	}
	if len(body) == 0 {
		resp.State.Raw = req.Plan.Raw // Only the local restore opt-in changed.
		return
	}
	requestCtx, cancel := mutationContext(ctx, timeout)
	defer cancel()
	var remote releasesRegistration
	if err := r.client.makeRequest(requestCtx, http.MethodPatch, r.idPath(data.UUID.ValueString()), body, &remote); err != nil {
		resp.Diagnostics.AddError("Unable to update registration", err.Error())
		return
	}
	resp.Diagnostics.Append(r.setState(ctx, &resp.State, data, remote)...)
}

func (r *releasesResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	data, diags := r.data(ctx, req.State)
	resp.Diagnostics.Append(diags...)
	timeout, diags := r.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	requestCtx, cancel := mutationContext(ctx, timeout)
	defer cancel()
	var remote releasesRegistration
	err := r.client.makeRequest(requestCtx, http.MethodPost, r.idPath(data.UUID.ValueString())+"/archive", map[string]interface{}{}, &remote)
	if err != nil && !isAPIStatus(err, http.StatusNotFound) {
		resp.Diagnostics.AddError("Unable to archive registration", err.Error())
	}
}

func (r *releasesResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("uuid"), req, resp)
}
