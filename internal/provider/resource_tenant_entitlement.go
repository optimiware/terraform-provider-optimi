package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                          = (*TenantEntitlementResource)(nil)
	_ resource.ResourceWithConfigure             = (*TenantEntitlementResource)(nil)
	_ resource.ResourceWithImportState           = (*TenantEntitlementResource)(nil)
	_ basetypes.StringTypable                    = jsonObjectStringType{}
	_ basetypes.StringValuableWithSemanticEquals = jsonObjectStringValue{}
)

// TenantEntitlementResource manages a tenant-level entitlement override on Optimi Platform.
type TenantEntitlementResource struct {
	data *ProviderData
}

type tenantEntitlementResourceModel struct {
	ID         types.String          `tfsdk:"id"`
	TenantID   types.String          `tfsdk:"tenant_id"`
	Name       types.String          `tfsdk:"name"`
	Enabled    types.Bool            `tfsdk:"enabled"`
	LimitsJSON jsonObjectStringValue `tfsdk:"limits_json"`
	IsOverride types.Bool            `tfsdk:"is_override"`
}

// NewTenantEntitlementResource constructs a new optimi_tenant_entitlement resource.
func NewTenantEntitlementResource() resource.Resource {
	return &TenantEntitlementResource{}
}

func (r *TenantEntitlementResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenant_entitlement"
}

func (r *TenantEntitlementResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a tenant-level entitlement override on Optimi Platform (`GET /v1/entitlements`, `PATCH /v1/entitlements/{name}`). Destroying this resource calls `PATCH /v1/entitlements/{name}` with `inherit = true` to restore the tenant's current edition defaults. This is a tenant-scoped resource that sends `X-Optimi-Tenant` and requires `billing:customer:read` / `billing:customer:manage`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite resource identifier in the format `<tenant_id>/<name>`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "UUID of the tenant sent in `X-Optimi-Tenant`. Falls back to the provider's `tenant_id` (`OPTIMI_TENANT_ID`) and persists the resolved value in state. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Catalog entitlement name (for example `exports`, `purge`, `smartedge`, or `spider_inventory`). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"enabled": schema.BoolAttribute{
				Required:            true,
				MarkdownDescription: "Whether the entitlement is enabled for this tenant.",
			},
			"limits_json": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				CustomType:          jsonObjectStringType{},
				MarkdownDescription: "JSON-encoded object of entitlement limits (for example `jsonencode({ exports_per_month = 500 })`). Semantically equivalent JSON objects (differing only in key order or whitespace) do not trigger drift. When omitted, existing server-side limits are preserved.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					entitlementLimitsJSONValidator{},
				},
			},
			"is_override": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether an explicit tenant override is currently active on Optimi Platform (preserved across edition changes).",
			},
		},
	}
}

func (r *TenantEntitlementResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *TenantEntitlementResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan tenantEntitlementResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	enabled := plan.Enabled.ValueBool()
	body := platformapi.PatchEntitlementRequest{
		Enabled: &enabled,
	}
	if !plan.LimitsJSON.IsNull() && !plan.LimitsJSON.IsUnknown() {
		limits, err := parseJSONObject(plan.LimitsJSON.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(
				path.Root("limits_json"),
				"Invalid Entitlement Limits JSON",
				err.Error(),
			)
			return
		}
		body.Limits = &limits
	}

	apiResp, err := r.data.Client.API().PatchEntitlementWithResponse(
		ctx,
		plan.Name.ValueString(),
		&platformapi.PatchEntitlementParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to set tenant entitlement", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to set tenant entitlement", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty payload after updating the entitlement.",
		)
		return
	}

	var state tenantEntitlementResourceModel
	if err := populateTenantEntitlementState(&state, tenantID, *apiResp.JSON200); err != nil {
		resp.Diagnostics.AddError("Unable to Encode Entitlement Limits", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *TenantEntitlementResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state tenantEntitlementResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().ListEntitlementsWithResponse(
		ctx,
		&platformapi.ListEntitlementsParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant entitlement", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant entitlement", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty entitlement list payload.",
		)
		return
	}

	var found *platformapi.Entitlement
	targetName := state.Name.ValueString()
	for i := range *apiResp.JSON200 {
		if (*apiResp.JSON200)[i].Name == targetName {
			found = &(*apiResp.JSON200)[i]
			break
		}
	}
	if found == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	if err := populateTenantEntitlementState(&state, tenantID, *found); err != nil {
		resp.Diagnostics.AddError("Unable to Encode Entitlement Limits", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *TenantEntitlementResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan tenantEntitlementResourceModel
	var config tenantEntitlementResourceModel
	var state tenantEntitlementResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	enabledUnchanged := plan.Enabled.Equal(state.Enabled)
	limitsUnchanged := plan.LimitsJSON.Equal(state.LimitsJSON)
	if !limitsUnchanged && !plan.LimitsJSON.IsNull() && !plan.LimitsJSON.IsUnknown() && !state.LimitsJSON.IsNull() && !state.LimitsJSON.IsUnknown() {
		eq, d := plan.LimitsJSON.StringSemanticEquals(ctx, state.LimitsJSON)
		resp.Diagnostics.Append(d...)
		if resp.Diagnostics.HasError() {
			return
		}
		limitsUnchanged = eq
	}
	if enabledUnchanged && limitsUnchanged && !state.IsOverride.IsNull() && state.IsOverride.ValueBool() {
		// Only JSON formatting (whitespace or key order) changed in configuration.
		newState := state
		newState.TenantID = types.StringValue(tenantID)
		newState.LimitsJSON = plan.LimitsJSON
		resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
		return
	}

	enabled := plan.Enabled.ValueBool()
	body := platformapi.PatchEntitlementRequest{
		Enabled: &enabled,
	}
	if !plan.LimitsJSON.IsNull() && !plan.LimitsJSON.IsUnknown() && (!config.LimitsJSON.IsNull() || !plan.LimitsJSON.Equal(state.LimitsJSON)) {
		limits, err := parseJSONObject(plan.LimitsJSON.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(
				path.Root("limits_json"),
				"Invalid Entitlement Limits JSON",
				err.Error(),
			)
			return
		}
		body.Limits = &limits
	}

	apiResp, err := r.data.Client.API().PatchEntitlementWithResponse(
		ctx,
		state.Name.ValueString(),
		&platformapi.PatchEntitlementParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant entitlement", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant entitlement", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty payload after updating the entitlement.",
		)
		return
	}

	var newState tenantEntitlementResourceModel
	if err := populateTenantEntitlementState(&newState, tenantID, *apiResp.JSON200); err != nil {
		resp.Diagnostics.AddError("Unable to Encode Entitlement Limits", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

func (r *TenantEntitlementResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state tenantEntitlementResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	inherit := true
	apiResp, err := r.data.Client.API().PatchEntitlementWithResponse(
		ctx,
		state.Name.ValueString(),
		&platformapi.PatchEntitlementParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PatchEntitlementRequest{
			Inherit: &inherit,
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to reset tenant entitlement", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to reset tenant entitlement", err)
		return
	}
}

func (r *TenantEntitlementResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := parseCompositeID(req.ID, 2)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected import ID in the format <tenant_id>/<name>: %v", err),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), formatCompositeID(parts[0], parts[1]))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), parts[1])...)
}

func populateTenantEntitlementState(state *tenantEntitlementResourceModel, tenantID string, item platformapi.Entitlement) error {
	limitsJSON, err := canonicalJSONObject(item.Limits)
	if err != nil {
		return err
	}

	state.ID = types.StringValue(formatCompositeID(tenantID, item.Name))
	state.TenantID = types.StringValue(tenantID)
	state.Name = types.StringValue(item.Name)
	state.Enabled = types.BoolValue(item.Enabled)
	state.LimitsJSON = newJSONObjectStringValue(limitsJSON)
	state.IsOverride = types.BoolPointerValue(item.IsOverride)
	return nil
}

// jsonObjectStringType is a custom Terraform string type representing a JSON
// object with semantic equality (ignoring whitespace and key ordering).
type jsonObjectStringType struct {
	basetypes.StringType
}

func (t jsonObjectStringType) Equal(o attr.Type) bool {
	other, ok := o.(jsonObjectStringType)
	if !ok {
		return false
	}
	return t.StringType.Equal(other.StringType)
}

func (t jsonObjectStringType) String() string {
	return "jsonObjectStringType"
}

func (t jsonObjectStringType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return jsonObjectStringValue{StringValue: in}, nil
}

func (t jsonObjectStringType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	attrValue, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	stringValue, ok := attrValue.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type of %T", attrValue)
	}
	stringValuable, diags := t.ValueFromString(ctx, stringValue)
	if diags.HasError() {
		return nil, fmt.Errorf("unexpected error converting StringValue to StringValuable: %v", diags)
	}
	return stringValuable, nil
}

func (t jsonObjectStringType) ValueType(_ context.Context) attr.Value {
	return jsonObjectStringValue{}
}

type jsonObjectStringValue struct {
	basetypes.StringValue
}

func newJSONObjectStringValue(v string) jsonObjectStringValue {
	return jsonObjectStringValue{StringValue: basetypes.NewStringValue(v)}
}

func (v jsonObjectStringValue) Type(_ context.Context) attr.Type {
	return jsonObjectStringType{}
}

func (v jsonObjectStringValue) Equal(o attr.Value) bool {
	other, ok := o.(jsonObjectStringValue)
	if !ok {
		return false
	}
	return v.StringValue.Equal(other.StringValue)
}

func (v jsonObjectStringValue) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	newValue, ok := newValuable.(jsonObjectStringValue)
	if !ok {
		diags.AddError(
			"Semantic Equality Check Error",
			fmt.Sprintf("Expected jsonObjectStringValue, got %T.", newValuable),
		)
		return false, diags
	}

	a, err := parseJSONObject(v.ValueString())
	if err != nil {
		return false, diags
	}
	b, err := parseJSONObject(newValue.ValueString())
	if err != nil {
		return false, diags
	}
	return reflect.DeepEqual(a, b), diags
}

type entitlementLimitsJSONValidator struct{}

func (v entitlementLimitsJSONValidator) Description(_ context.Context) string {
	return "value must be a valid JSON object"
}

func (v entitlementLimitsJSONValidator) MarkdownDescription(_ context.Context) string {
	return "value must be a valid JSON object (for example `jsonencode({ exports_per_month = 500 })`)"
}

func (v entitlementLimitsJSONValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if _, err := parseJSONObject(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Entitlement Limits JSON",
			fmt.Sprintf("Attribute %s must be a valid JSON object: %v", req.Path, err),
		)
	}
}

// parseJSONObject decodes raw as a single JSON object with no trailing tokens.
func parseJSONObject(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("JSON object must not be empty")
	}

	dec := json.NewDecoder(strings.NewReader(trimmed))
	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("unexpected trailing data after JSON object")
	}

	obj, ok := val.(map[string]any)
	if !ok {
		return nil, errors.New("expected a JSON object (key-value map)")
	}
	return obj, nil
}

// canonicalJSONObject encodes a limits map into deterministic compact JSON with
// sorted keys. A nil pointer or nil map encodes to "{}".
func canonicalJSONObject(limits *map[string]any) (string, error) {
	if limits == nil || *limits == nil {
		return "{}", nil
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(*limits); err != nil {
		return "", fmt.Errorf("encode entitlement limits JSON: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
