package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*ProviderZoneResource)(nil)
	_ resource.ResourceWithConfigure   = (*ProviderZoneResource)(nil)
	_ resource.ResourceWithImportState = (*ProviderZoneResource)(nil)
)

// ProviderZoneResource manages a provider zone (or service scope) of an account.
type ProviderZoneResource struct {
	data *ProviderData
}

type providerZoneResourceModel struct {
	ID                types.String `tfsdk:"id"`
	TenantID          types.String `tfsdk:"tenant_id"`
	ProviderAccountID types.String `tfsdk:"provider_account_id"`
	ExternalZoneID    types.String `tfsdk:"external_zone_id"`
	ZoneName          types.String `tfsdk:"zone_name"`
	Active            types.Bool   `tfsdk:"active"`
}

// NewProviderZoneResource constructs a new optimi_provider_zone resource.
func NewProviderZoneResource() resource.Resource {
	return &ProviderZoneResource{}
}

func (r *ProviderZoneResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_provider_zone"
}

func (r *ProviderZoneResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a provider zone or service scope of a tenant provider account (`/v1/provider-accounts/{accountId}/zones`). The account and external zone ID are immutable; `zone_name` and `active` can be updated. Tenant-scoped resource that requires `X-Optimi-Tenant`. Import with `<tenant_id>/<zone_id>` or a bare zone UUID when the provider has a default `tenant_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the provider zone assigned by Optimi Platform.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Tenant UUID sent in `X-Optimi-Tenant`. Falls back to the provider's `tenant_id` (or `OPTIMI_TENANT_ID`). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"provider_account_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "UUID of the tenant provider account that owns this zone. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"external_zone_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Provider-native zone or service identifier, for example the Cloudflare zone ID. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"zone_name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Zone or service name shown by the Platform, for example `example.com`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"active": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Whether the zone is active. Defaults to `true`.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (r *ProviderZoneResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *ProviderZoneResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_provider_zone. Please report this issue to the provider developers.",
		)
		return
	}

	var plan providerZoneResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	body := platformapi.CreateProviderZoneRequest{
		ExternalZoneId: strings.TrimSpace(plan.ExternalZoneID.ValueString()),
	}
	if !plan.ZoneName.IsNull() && !plan.ZoneName.IsUnknown() {
		name := strings.TrimSpace(plan.ZoneName.ValueString())
		body.ZoneName = &name
	}

	apiResp, err := r.data.Client.API().CreateProviderZoneWithResponse(
		ctx,
		strings.TrimSpace(plan.ProviderAccountID.ValueString()),
		&platformapi.CreateProviderZoneParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create provider zone", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create provider zone", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"POST /v1/provider-accounts/{accountId}/zones returned a successful status without a JSON zone payload.",
		)
		return
	}

	state := providerZoneResourceModel{TenantID: types.StringValue(tenantID)}
	populateProviderZoneState(&state, *apiResp.JSON201)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *ProviderZoneResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_provider_zone. Please report this issue to the provider developers.",
		)
		return
	}

	var state providerZoneResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().ListAllProviderZonesWithResponse(
		ctx,
		&platformapi.ListAllProviderZonesParams{XOptimiTenant: tenantHeader(tenantID)},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read provider zone", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read provider zone", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/provider-zones returned a successful status without a JSON zone payload.",
		)
		return
	}

	zoneID := state.ID.ValueString()
	for _, zone := range apiResp.JSON200.Items {
		if zone.Id == zoneID {
			nextState := providerZoneResourceModel{TenantID: types.StringValue(tenantID)}
			populateProviderZoneState(&nextState, zone)
			resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *ProviderZoneResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_provider_zone. Please report this issue to the provider developers.",
		)
		return
	}

	var plan providerZoneResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state providerZoneResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if plan.Active.Equal(state.Active) && plan.ZoneName.Equal(state.ZoneName) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	active := plan.Active.ValueBool()
	body := platformapi.PatchProviderZoneRequest{Active: &active}
	if !plan.ZoneName.IsNull() && !plan.ZoneName.IsUnknown() {
		name := strings.TrimSpace(plan.ZoneName.ValueString())
		body.ZoneName = &name
	}

	apiResp, err := r.data.Client.API().PatchProviderZoneWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchProviderZoneParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update provider zone", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update provider zone", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"PATCH /v1/provider-zones/{zoneId} returned a successful status without a JSON zone payload.",
		)
		return
	}

	nextState := providerZoneResourceModel{TenantID: types.StringValue(tenantID)}
	populateProviderZoneState(&nextState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *ProviderZoneResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_provider_zone. Please report this issue to the provider developers.",
		)
		return
	}

	var state providerZoneResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().DeleteProviderZoneWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.DeleteProviderZoneParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete provider zone", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete provider zone", err)
		return
	}
}

func (r *ProviderZoneResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	raw := strings.TrimSpace(req.ID)
	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 1:
		if r.data == nil || strings.TrimSpace(r.data.DefaultTenantID) == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				"Expected <tenant_id>/<zone_id> for optimi_provider_zone when the provider has no default tenant_id.",
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), raw)...)
	case 2:
		tenantID := strings.TrimSpace(parts[0])
		zoneID := strings.TrimSpace(parts[1])
		if tenantID == "" || zoneID == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				fmt.Sprintf("Invalid import ID %q: expected <tenant_id>/<zone_id>.", req.ID),
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), zoneID)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	default:
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected <tenant_id>/<zone_id> for optimi_provider_zone, got %q.", req.ID),
		)
	}
}

func populateProviderZoneState(state *providerZoneResourceModel, zone platformapi.ProviderZone) {
	state.ID = types.StringValue(zone.Id)
	state.ProviderAccountID = types.StringValue(zone.ProviderAccountId)
	state.ExternalZoneID = types.StringValue(zone.ExternalZoneId)
	if zone.ZoneName != nil {
		state.ZoneName = types.StringValue(*zone.ZoneName)
	} else {
		state.ZoneName = types.StringValue("")
	}
	state.Active = types.BoolValue(zone.Active)
}
