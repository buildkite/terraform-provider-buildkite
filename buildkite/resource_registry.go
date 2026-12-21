package buildkite

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/MakeNowJust/heredoc"
	bkplanmodifier "github.com/buildkite/terraform-provider-buildkite/internal/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	resource_schema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/retry"
)

type registryResource struct {
	client *Client
}

type registryResourceModel struct {
	ID           types.String `tfsdk:"id"`
	UUID         types.String `tfsdk:"uuid"`
	Name         types.String `tfsdk:"name"`
	Ecosystem    types.String `tfsdk:"ecosystem"`
	Description  types.String `tfsdk:"description"`
	Emoji        types.String `tfsdk:"emoji"`
	Color        types.String `tfsdk:"color"`
	OIDCPolicy   types.String `tfsdk:"oidc_policy"`
	Public       types.Bool   `tfsdk:"public"`
	RegistryType types.String `tfsdk:"registry_type"`
	Slug         types.String `tfsdk:"slug"`
	TeamIDs      types.List   `tfsdk:"team_ids"`
}

func newRegistryResource() resource.Resource {
	return &registryResource{}
}

func (p *registryResource) Metadata(ctx context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_registry"
}

func (p *registryResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	p.client = req.ProviderData.(*Client)
}

func (p *registryResource) Schema(ctx context.Context, req resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = resource_schema.Schema{
		MarkdownDescription: heredoc.Doc(`
			This resource allows you to create and manage a Buildkite Registry.
			Find out more information in our [documentation](https://buildkite.com/docs/package-registries).
		`),
		Attributes: map[string]resource_schema.Attribute{
			"id": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The GraphQL ID of the registry.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"uuid": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The UUID of the registry.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"slug": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The slug of the registry.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					bkplanmodifier.UseStateIfUnchanged("name"),
				},
			},
			"name": resource_schema.StringAttribute{
				MarkdownDescription: "The name of the registry. Can only contain numbers and letters, no spaces or special characters.",
				Required:            true,
			},
			"ecosystem": resource_schema.StringAttribute{
				MarkdownDescription: "The ecosystem of the registry. This value cannot be changed after creation.",
				Required:            true,
			},
			"description": resource_schema.StringAttribute{
				Optional: true,
				MarkdownDescription: heredoc.Doc(`
					This is a description for the registry, this may describe the usage for it, the region, or something else
					which would help identify the registry's purpose.
				`),
			},
			"emoji": resource_schema.StringAttribute{
				Optional: true,
				MarkdownDescription: heredoc.Doc(`
					An emoji to use with the registry, this can either be set using :buildkite: notation, or with the
					emoji itself, such as 🚀.
				`),
			},
			"color": resource_schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "A color representation of the registry. Accepts hex codes, eg #BADA55.",
			},
			"oidc_policy": resource_schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "The registry's OIDC policy, in YAML format.",
			},
			"public": resource_schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the registry is publicly accessible.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"registry_type": resource_schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The type of the registry (e.g. `source`).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"team_ids": resource_schema.ListAttribute{
				Required:            true,
				MarkdownDescription: "The team UUIDs that have access to the registry. At least one team must be specified. This value cannot be changed after creation.",
				ElementType:         types.StringType,
			},
		},
	}
}

func (p *registryResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var state *registryResourceModel

	diags := req.Plan.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	timeout, diags := p.client.createTimeout(ctx)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	registriesPath := fmt.Sprintf("/v2/packages/organizations/%s/registries", p.client.organization)
	var result registryAPIResponse
	var responseErr error
	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		url := p.client.restURL + registriesPath

		reqBody := map[string]interface{}{
			"name":      state.Name.ValueString(),
			"ecosystem": state.Ecosystem.ValueString(),
		}

		// Add optional fields if they're set
		if !state.Description.IsNull() && !state.Description.IsUnknown() {
			reqBody["description"] = state.Description.ValueString()
		}
		if !state.Emoji.IsNull() && !state.Emoji.IsUnknown() {
			reqBody["emoji"] = state.Emoji.ValueString()
		}
		if !state.Color.IsNull() && !state.Color.IsUnknown() {
			reqBody["color"] = state.Color.ValueString()
		}
		if !state.OIDCPolicy.IsNull() && !state.OIDCPolicy.IsUnknown() {
			reqBody["oidc_policy"] = state.OIDCPolicy.ValueString()
		}

		// Get team IDs from the state
		if !state.TeamIDs.IsNull() && !state.TeamIDs.IsUnknown() {
			teamIDs := make([]string, 0)
			teamIDsElements := state.TeamIDs.Elements()

			for _, element := range teamIDsElements {
				if strVal, ok := element.(types.String); ok {
					teamIDs = append(teamIDs, strVal.ValueString())
				}
			}

			if len(teamIDs) > 0 {
				reqBody["team_ids"] = teamIDs
			}
		}

		// Marshal the request body to JSON
		jsonBody, err := json.Marshal(reqBody)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error marshaling request body: %w", err))
		}

		// Create the HTTP request
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewBuffer(jsonBody))
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error creating HTTP request: %w", err))
		}

		// Set request headers
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		// Execute the HTTP request
		resp, err := p.client.http.Do(req)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error making HTTP request: %w", err))
		}
		defer resp.Body.Close()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			bodyBytes, _ := io.ReadAll(resp.Body)
			return retry.NonRetryableError(fmt.Errorf("error creating registry (status %d): %s", resp.StatusCode, string(bodyBytes)))
		}

		// A 2xx means the POST succeeded. Never retry it to recover a broken response.
		responseErr = json.NewDecoder(resp.Body).Decode(&result)
		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error creating registry",
			fmt.Sprintf("Could not create registry: %s", err),
		)
		return
	}

	if responseErr != nil {
		// A decoder can populate some fields before returning an error.
		result = registryAPIResponse{}
	} else if result.ID == "" || result.GraphQLID == "" || result.Slug == "" {
		responseErr = fmt.Errorf("missing registry ID or slug")
	}
	if responseErr != nil {
		readCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		result, err = p.readCreatedRegistry(readCtx, registriesPath, state, result)
		if err != nil {
			detail := fmt.Sprintf("Buildkite accepted the create for registry %q but returned an incomplete response (%s). The provider could not read the registry: %s.", state.Name.ValueString(), responseErr, err)
			if result.Slug != "" {
				// Keep the teams sent on create: a refresh returns all teams with access,
				// and Terraform cannot change team_ids after creation.
				partial := registryResourceModel{
					Slug:      types.StringValue(result.Slug),
					Name:      types.StringValue(result.Name),
					Ecosystem: types.StringValue(result.Ecosystem),
					TeamIDs:   state.TeamIDs,
				}
				resp.Diagnostics.Append(resp.State.Set(ctx, &partial)...)
				detail += " Terraform will plan to replace the registry. Check it in Buildkite before applying again."
			} else {
				detail += " Check the registry in Buildkite and run terraform import <address> <slug> before applying again."
			}
			resp.Diagnostics.AddError("Unable to read created registry", detail)
			return
		}
	}
	mapRegistryResponseToModel(&result, state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// On error, return a slug only if it identifies the new registry. Both Read and Delete use it.
func (p *registryResource) readCreatedRegistry(ctx context.Context, registriesPath string, plan *registryResourceModel, created registryAPIResponse) (registryAPIResponse, error) {
	var candidates []registryAPIResponse
	if created.Slug != "" {
		var registry registryAPIResponse
		if err := p.client.makeRequest(ctx, http.MethodGet, registriesPath+"/"+created.Slug, nil, &registry); err != nil {
			if created.Name == plan.Name.ValueString() && created.Ecosystem == plan.Ecosystem.ValueString() {
				return created, err
			}
			return registryAPIResponse{}, err
		}
		candidates = []registryAPIResponse{registry}
	} else {
		// Names are unique within an organization, but the API generates the slug.
		var err error
		candidates, err = getAllPages[registryAPIResponse](ctx, p.client, registriesPath)
		if err != nil {
			return registryAPIResponse{}, err
		}
	}
	var match registryAPIResponse
	for _, candidate := range candidates {
		if candidate.Name != plan.Name.ValueString() || candidate.Ecosystem != plan.Ecosystem.ValueString() {
			continue
		}
		if match.Slug != "" || candidate.Slug == "" ||
			(created.Slug != "" && created.Slug != candidate.Slug) ||
			(created.ID != "" && created.ID != candidate.ID) ||
			(created.GraphQLID != "" && created.GraphQLID != candidate.GraphQLID) {
			return registryAPIResponse{}, fmt.Errorf("conflicting registry identities")
		}
		match = candidate
	}
	if match.Slug == "" {
		return registryAPIResponse{}, fmt.Errorf("no matching registry found")
	}
	if match.ID == "" || match.GraphQLID == "" {
		return match, fmt.Errorf("registry is missing an ID")
	}
	return match, nil
}

// Implementation for Read function with team_ids handling
func (p *registryResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var registryNotFound bool
	var state *registryResourceModel

	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := p.client.readTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if state.Slug.IsNull() || state.Slug.ValueString() == "" {
		resp.Diagnostics.AddError(
			"Error reading registry",
			"Registry slug is not set in state. Please re-import the resource using: terraform import <address> <slug>",
		)
		return
	}

	err := retry.RetryContext(requestCtx, timeout, func() *retry.RetryError {
		url := fmt.Sprintf("%s/v2/packages/organizations/%s/registries/%s", p.client.restURL, p.client.organization, state.Slug.ValueString())

		req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, url, nil)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error creating HTTP request: %w", err))
		}

		req.Header.Set("Accept", "application/json")

		resp, err := p.client.http.Do(req)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error making HTTP request: %w", err))
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			registryNotFound = true
			return nil
		}

		if resp.StatusCode >= 400 {
			bodyBytes, _ := io.ReadAll(resp.Body)
			return retry.NonRetryableError(fmt.Errorf("error reading registry (status %d): %s", resp.StatusCode, string(bodyBytes)))
		}

		var result registryAPIResponse
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return retry.NonRetryableError(fmt.Errorf("error decoding response body: %w", err))
		}

		mapRegistryResponseToModel(&result, state)

		return nil
	})

	if registryNotFound {
		resp.Diagnostics.AddWarning(
			"Registry not found",
			fmt.Sprintf("Registry %s was not found, removing from state", state.Slug.ValueString()),
		)
		resp.State.RemoveResource(ctx)
		return
	}

	if err != nil {
		resp.Diagnostics.AddError(
			"Error reading registry",
			fmt.Sprintf("Could not read registry: %s", err),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Implementation for Update function with team_ids handling
func (p *registryResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state *registryResourceModel

	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)

	diags = req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := p.client.updateTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	if state.Slug.IsNull() || state.Slug.ValueString() == "" {
		resp.Diagnostics.AddError(
			"Error updating registry",
			"Registry slug is not set in state. Please re-import the resource using: terraform import <address> <slug>",
		)
		return
	}

	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		url := fmt.Sprintf("%s/v2/packages/organizations/%s/registries/%s", p.client.restURL, p.client.organization, state.Slug.ValueString())

		reqBody := map[string]interface{}{
			"name": plan.Name.ValueString(),
		}

		if !plan.Description.IsNull() && !plan.Description.IsUnknown() {
			reqBody["description"] = plan.Description.ValueString()
		} else if !state.Description.IsNull() {
			reqBody["description"] = nil
		}
		if !plan.Emoji.IsNull() && !plan.Emoji.IsUnknown() {
			reqBody["emoji"] = plan.Emoji.ValueString()
		} else if !state.Emoji.IsNull() {
			reqBody["emoji"] = nil
		}
		if !plan.Color.IsNull() && !plan.Color.IsUnknown() {
			reqBody["color"] = plan.Color.ValueString()
		} else if !state.Color.IsNull() {
			reqBody["color"] = nil
		}
		if !plan.OIDCPolicy.IsNull() && !plan.OIDCPolicy.IsUnknown() {
			reqBody["oidc_policy"] = plan.OIDCPolicy.ValueString()
		} else if !state.OIDCPolicy.IsNull() {
			reqBody["oidc_policy"] = nil
		}

		jsonBody, err := json.Marshal(reqBody)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error marshaling request body: %w", err))
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewBuffer(jsonBody))
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error creating HTTP request: %w", err))
		}

		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		resp, err := p.client.http.Do(req)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error making HTTP request: %w", err))
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			return retry.NonRetryableError(fmt.Errorf("registry %s not found, it may have been deleted outside of Terraform", state.Slug.ValueString()))
		} else if resp.StatusCode >= 400 {
			bodyBytes, _ := io.ReadAll(resp.Body)
			return retry.NonRetryableError(fmt.Errorf("error updating registry (status %d): %s", resp.StatusCode, string(bodyBytes)))
		}

		var result registryAPIResponse
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return retry.NonRetryableError(fmt.Errorf("error decoding response body: %w", err))
		}

		mapRegistryResponseToModel(&result, plan)

		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error updating registry",
			fmt.Sprintf("Could not update registry: %s", err),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// registryAPIResponse represents the JSON shape returned by the Packages REST API
// for registry endpoints (GET, POST, PUT).
type registryAPIResponse struct {
	GraphQLID    string   `json:"graphql_id"`
	ID           string   `json:"id"`
	Slug         string   `json:"slug"`
	Name         string   `json:"name"`
	Ecosystem    string   `json:"ecosystem"`
	Description  *string  `json:"description"`
	Emoji        *string  `json:"emoji"`
	Color        *string  `json:"color"`
	OIDCPolicy   *string  `json:"oidc_policy"`
	Public       bool     `json:"public"`
	RegistryType string   `json:"type"`
	TeamIDs      []string `json:"team_ids"`
}

// mapRegistryResponseToModel maps an API response onto a Terraform resource model.
func mapRegistryResponseToModel(result *registryAPIResponse, model *registryResourceModel) {
	model.ID = types.StringValue(result.GraphQLID)
	model.UUID = types.StringValue(result.ID)
	model.Slug = types.StringValue(result.Slug)
	model.Name = types.StringValue(result.Name)
	model.Ecosystem = types.StringValue(result.Ecosystem)
	model.Description = optionalStringValue(result.Description)
	model.Emoji = optionalStringValue(result.Emoji)
	model.Color = optionalStringValue(result.Color)
	model.OIDCPolicy = optionalStringValue(result.OIDCPolicy)
	model.Public = types.BoolValue(result.Public)
	model.RegistryType = types.StringValue(result.RegistryType)
	model.TeamIDs = handleTeamIDs(result.TeamIDs, model.TeamIDs)
}

// Ensures consistent handling of team_ids field
func handleTeamIDs(apiTeamIDs []string, existing types.List) types.List {
	// team_ids is only used at creation, while the API returns every team that currently has
	// access, so keep the configured value and only fall back to the API's (e.g. after import)
	if !existing.IsNull() && !existing.IsUnknown() && len(existing.Elements()) > 0 {
		return existing
	}
	if len(apiTeamIDs) > 0 {
		// API returned team IDs, set them in the state
		teamIDElements := make([]attr.Value, 0, len(apiTeamIDs))
		for _, id := range apiTeamIDs {
			teamIDElements = append(teamIDElements, types.StringValue(id))
		}

		teamIDsList, diags := types.ListValue(types.StringType, teamIDElements)
		if diags.HasError() {
			// If there's an error, preserve the original value
			return existing
		}
		return teamIDsList
	}
	// No team IDs present, set to null
	return types.ListNull(types.StringType)
}

// optionalStringValue maps a nullable API response field to the appropriate Terraform type.
// nil (JSON null or omitted) becomes types.StringNull(); non-nil becomes types.StringValue.
func optionalStringValue(s *string) types.String {
	if s == nil {
		return types.StringNull()
	}
	return types.StringValue(*s)
}

func (p *registryResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state *registryResourceModel

	diags := req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	timeout, diags := p.client.deleteTimeout(ctx)
	resp.Diagnostics.Append(diags...)

	if resp.Diagnostics.HasError() {
		return
	}

	if state.Slug.IsNull() || state.Slug.ValueString() == "" {
		resp.Diagnostics.AddError(
			"Error deleting registry",
			"Registry slug is not set in state. Please re-import the resource using: terraform import <address> <slug>",
		)
		return
	}

	err := retryMutation(ctx, timeout, func(ctx context.Context) *retry.RetryError {
		url := fmt.Sprintf("%s/v2/packages/organizations/%s/registries/%s", p.client.restURL, p.client.organization, state.Slug.ValueString())

		// Create the HTTP request
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error creating HTTP request: %w", err))
		}

		// Execute the HTTP request
		resp, err := p.client.http.Do(req)
		if err != nil {
			return retry.NonRetryableError(fmt.Errorf("error making HTTP request: %w", err))
		}
		defer resp.Body.Close()

		// If the registry was already deleted, consider the delete successful
		if resp.StatusCode == http.StatusNotFound {
			return nil
		}

		// Check for successful response
		if resp.StatusCode >= 400 {
			bodyBytes, _ := io.ReadAll(resp.Body)
			return retry.NonRetryableError(fmt.Errorf("error deleting registry (status %d): %s", resp.StatusCode, string(bodyBytes)))
		}

		return nil
	})
	if err != nil {
		resp.Diagnostics.AddError(
			"Error deleting registry",
			fmt.Sprintf("Could not delete registry: %s", err),
		)
		return
	}

	// Resource successfully deleted
	resp.State.RemoveResource(ctx)
}

// ModifyPlan is called by the Terraform Framework during planning
func (r *registryResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// If there is no plan, we have nothing to do
	if req.Plan.Raw.IsNull() {
		return
	}

	// Get the current plan
	var plan registryResourceModel
	diags := req.Plan.Get(ctx, &plan)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Get the current state
	if req.State.Raw.IsNull() {
		// No state means this is a create, nothing to do
		return
	}

	var state registryResourceModel
	diags = req.State.Get(ctx, &state)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Check if name has changed
	if !plan.Name.Equal(state.Name) {
		// If name changed, mark slug as unknown since it will be regenerated by the API
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("slug"), types.StringUnknown())...)
	}

	// Reject changes to immutable fields at plan time
	if !plan.Ecosystem.Equal(state.Ecosystem) {
		resp.Diagnostics.AddError(
			"Ecosystem change detected",
			"The ecosystem attribute cannot be changed after registry creation. This restriction is enforced by the Buildkite API.",
		)
	}

	if !plan.TeamIDs.Equal(state.TeamIDs) {
		resp.Diagnostics.AddError(
			"Team IDs change detected",
			"The team_ids attribute cannot be changed after registry creation. This restriction is enforced by the Buildkite API.",
		)
	}
}

func (r *registryResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("slug"), req, resp)

	// After import, we'll need to do a read to get the proper data into the state
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), types.StringNull())...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("uuid"), types.StringNull())...)
}
