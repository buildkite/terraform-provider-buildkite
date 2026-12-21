package buildkite

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	fwdatasource "github.com/hashicorp/terraform-plugin-framework/datasource"
	datasourceschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// Helpers for driving resources directly, without the acceptance test harness and the live
// organization it needs.

// nullObjectWith builds a value of schemaType in which every attribute is null except those in set.
// Unit tests care about a handful of attributes, and the schemas here have dozens; a null default
// keeps a test's setup to the attributes that actually drive the code path under test.
func nullObjectWith(ctx context.Context, t *testing.T, schemaType attr.Type, set map[string]tftypes.Value) tftypes.Value {
	t.Helper()

	objectType, ok := schemaType.TerraformType(ctx).(tftypes.Object)
	if !ok {
		t.Fatal("Expected the schema to be an object")
	}

	attributes := make(map[string]tftypes.Value, len(objectType.AttributeTypes))
	for name, attributeType := range objectType.AttributeTypes {
		attributes[name] = tftypes.NewValue(attributeType, nil)
	}
	for name, value := range set {
		if _, ok := attributes[name]; !ok {
			t.Fatalf("Attribute %q is not in the schema", name)
		}
		attributes[name] = value
	}

	return tftypes.NewValue(objectType, attributes)
}

// diagnosticsContain reports whether any error diagnostic mentions text, in either its summary or
// its detail, so a test can assert on the failure it set up without depending on the full
// diagnostic wording or on the count, which a method driven outside the framework picks up extras
// from.
func diagnosticsContain(diags diag.Diagnostics, text string) bool {
	for _, d := range diags.Errors() {
		if strings.Contains(d.Summary(), text) || strings.Contains(d.Detail(), text) {
			return true
		}
	}

	return false
}

// resourceSchema is the schema a resource declares. A test that drives CRUD methods directly has to
// fetch it itself, with no acceptance harness to do that, and every caller wants the diagnostics
// checked rather than a zero schema that fails later as a confusing type error.
func resourceSchema(ctx context.Context, t *testing.T, r fwresource.Resource) schema.Schema {
	t.Helper()

	var resp fwresource.SchemaResponse
	r.Schema(ctx, fwresource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Schema() diagnostics = %v", resp.Diagnostics)
	}

	return resp.Schema
}

// datasourceSchema is resourceSchema for a data source, whose Schema method takes its own request
// and response types rather than the resource ones.
func datasourceSchema(ctx context.Context, t *testing.T, d fwdatasource.DataSource) datasourceschema.Schema {
	t.Helper()

	var resp fwdatasource.SchemaResponse
	d.Schema(ctx, fwdatasource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Schema() diagnostics = %v", resp.Diagnostics)
	}

	return resp.Schema
}

func createResponseFor(ctx context.Context, t *testing.T, r fwresource.Resource, plan map[string]tftypes.Value) fwresource.CreateResponse {
	t.Helper()

	schema := resourceSchema(ctx, t, r)
	raw := nullObjectWith(ctx, t, schema.Type(), plan)
	resp := fwresource.CreateResponse{State: tfsdk.State{Schema: schema, Raw: tftypes.NewValue(schema.Type().TerraformType(ctx), nil)}}
	r.Create(ctx, fwresource.CreateRequest{Plan: tfsdk.Plan{Schema: schema, Raw: raw}, Config: tfsdk.Config{Schema: schema, Raw: raw}}, &resp)

	return resp
}

// updateRequestFor builds the request and response an Update method is driven with. resp starts at
// prior state because that is what the framework hands a provider
// (fwserver.server_updateresource.go: "Require explicit provider updates for tracking successful
// updates"), so a test that seeded it empty would not notice an Update that recorded nothing.
func updateRequestFor(ctx context.Context, t *testing.T, resourceSchema schema.Schema, prior, planned map[string]tftypes.Value) (fwresource.UpdateRequest, fwresource.UpdateResponse) {
	t.Helper()

	priorRaw := nullObjectWith(ctx, t, resourceSchema.Type(), prior)
	plannedRaw := nullObjectWith(ctx, t, resourceSchema.Type(), planned)

	req := fwresource.UpdateRequest{
		Plan:   tfsdk.Plan{Schema: resourceSchema, Raw: plannedRaw},
		State:  tfsdk.State{Schema: resourceSchema, Raw: priorRaw},
		Config: tfsdk.Config{Schema: resourceSchema, Raw: plannedRaw},
	}
	resp := fwresource.UpdateResponse{State: tfsdk.State{Schema: resourceSchema, Raw: priorRaw}}

	return req, resp
}
