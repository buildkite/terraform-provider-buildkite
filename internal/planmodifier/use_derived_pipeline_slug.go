package planmodifier

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type useDerivedPipelineSlugModifier struct{}

// Description implements planmodifier.String.
func (useDerivedPipelineSlugModifier) Description(context.Context) string {
	return "Once set, the value of this attribute in state will only change if the dependent attribute changes."
}

// MarkdownDescription implements planmodifier.String.
func (useDerivedPipelineSlugModifier) MarkdownDescription(context.Context) string {
	return "Once set, the value of this attribute in state will only change if the dependent attribute changes."
}

// PlanModifyString implements planmodifier.String.
//
// Without a configured slug, the API generates one from the name only when the name changes. It
// keeps the current slug otherwise, including a custom slug that was removed from configuration.
func (m useDerivedPipelineSlugModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	// Nothing to keep on create, and a configured slug is planned as configured
	if req.StateValue.IsNull() || !req.ConfigValue.IsNull() {
		return
	}

	var planName, stateName types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("name"), &planName)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("name"), &stateName)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if planName.Equal(stateName) {
		resp.PlanValue = req.StateValue
		return
	}
	resp.PlanValue = types.StringUnknown()
}

func UseDerivedPipelineSlug() planmodifier.String {
	return useDerivedPipelineSlugModifier{}
}
