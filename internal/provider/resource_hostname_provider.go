package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*HostnameProviderResource)(nil)
	_ resource.ResourceWithConfigure   = (*HostnameProviderResource)(nil)
	_ resource.ResourceWithImportState = (*HostnameProviderResource)(nil)
)

// HostnameProviderResource manages one hostname-to-provider routing binding.
type HostnameProviderResource struct {
	data *ProviderData
}

type hostnameProviderResourceModel struct {
	ID                  types.String `tfsdk:"id"`
	TenantID            types.String `tfsdk:"tenant_id"`
	Hostname            types.String `tfsdk:"hostname"`
	HostnameID          types.String `tfsdk:"hostname_id"`
	ProviderAccountID   types.String `tfsdk:"provider_account_id"`
	ProviderZoneID      types.String `tfsdk:"provider_zone_id"`
	ProviderZoneName    types.String `tfsdk:"provider_zone_name"`
	ProviderCode        types.String `tfsdk:"provider_code"`
	ProviderDisplayName types.String `tfsdk:"provider_display_name"`
	ExternalAccountID   types.String `tfsdk:"external_account_id"`
	Active              types.Bool   `tfsdk:"active"`
	CreatedAt           types.String `tfsdk:"created_at"`
	UpdatedAt           types.String `tfsdk:"updated_at"`
}

// NewHostnameProviderResource constructs a new optimi_hostname_provider resource.
func NewHostnameProviderResource() resource.Resource {
	return &HostnameProviderResource{}
}

func (r *HostnameProviderResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_hostname_provider"
}

func (r *HostnameProviderResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		DeprecationMessage:  "Hostnames are runtime inventory, not Terraform configuration (ADR 0003). Use optimi_provider_account and optimi_provider_zone.",
		MarkdownDescription: "Manages a hostname-to-provider routing binding (`/v1/hostname-providers`), for example a Cloudflare zone serving a hostname. The binding is an upsert keyed by hostname and provider account; `provider_zone_id` and `active` are updateable. Tenant-scoped resource that requires `X-Optimi-Tenant`. Import with `<tenant_id>/<binding_id>` or a bare binding UUID when the provider has a default `tenant_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the hostname provider binding.",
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
			"hostname": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Exact DNS hostname of the routing binding. The hostname inventory row must already exist. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"hostname_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "UUID of the hostname inventory row that owns this binding.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_account_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "UUID of the provider account serving the hostname. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"provider_zone_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Provider zone or service UUID (for example a Cloudflare zone). Optional for account-scoped providers such as CDNetworks.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_zone_name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Display name of the provider zone, when known.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_code": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Provider code (for example `cloudflare`), when known.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"provider_display_name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Provider display name, when known.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"external_account_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Provider-side account identifier, when known.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"active": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Whether the binding is active. Defaults to `true`.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the binding was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the binding was last updated.",
			},
		},
	}
}

func (r *HostnameProviderResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *HostnameProviderResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_hostname_provider. Please report this issue to the provider developers.",
		)
		return
	}

	var plan hostnameProviderResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().UpsertHostnameProviderWithResponse(
		ctx,
		&platformapi.UpsertHostnameProviderParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		upsertHostnameProviderBody(plan),
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create hostname provider binding", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create hostname provider binding", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"POST /v1/hostname-providers returned a successful status without a JSON binding payload.",
		)
		return
	}

	state := hostnameProviderResourceModel{TenantID: types.StringValue(tenantID)}
	if !setHostnameProviderResourceState(ctx, &state, *apiResp.JSON200, r.data.Client, tenantID, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *HostnameProviderResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_hostname_provider. Please report this issue to the provider developers.",
		)
		return
	}

	var state hostnameProviderResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	params := &platformapi.ListHostnameProvidersParams{XOptimiTenant: tenantHeader(tenantID)}
	if !state.HostnameID.IsNull() && !state.HostnameID.IsUnknown() && strings.TrimSpace(state.HostnameID.ValueString()) != "" {
		hostnameID := platformapi.HostnameID(strings.TrimSpace(state.HostnameID.ValueString()))
		params.HostnameId = &hostnameID
	}

	apiResp, err := r.data.Client.API().ListHostnameProvidersWithResponse(ctx, params)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read hostname provider binding", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read hostname provider binding", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/hostname-providers returned a successful status without a JSON binding page.",
		)
		return
	}

	bindingID := state.ID.ValueString()
	var binding *platformapi.HostnameProviderBinding
	for i := range apiResp.JSON200.Items {
		if apiResp.JSON200.Items[i].Id == bindingID {
			binding = &apiResp.JSON200.Items[i]
			break
		}
	}
	if binding == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	nextState := hostnameProviderResourceModel{TenantID: types.StringValue(tenantID)}
	if !setHostnameProviderResourceState(ctx, &nextState, *binding, r.data.Client, tenantID, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *HostnameProviderResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_hostname_provider. Please report this issue to the provider developers.",
		)
		return
	}

	var plan hostnameProviderResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state hostnameProviderResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	body := upsertHostnameProviderBody(plan)
	if body.ProviderZoneId == nil && !state.ProviderZoneID.IsNull() && !state.ProviderZoneID.IsUnknown() {
		zoneID := strings.TrimSpace(state.ProviderZoneID.ValueString())
		if zoneID != "" {
			body.ProviderZoneId = &zoneID
		}
	}

	apiResp, err := r.data.Client.API().UpsertHostnameProviderWithResponse(
		ctx,
		&platformapi.UpsertHostnameProviderParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update hostname provider binding", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update hostname provider binding", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"POST /v1/hostname-providers returned a successful status without a JSON binding payload.",
		)
		return
	}

	nextState := hostnameProviderResourceModel{TenantID: types.StringValue(tenantID)}
	if !setHostnameProviderResourceState(ctx, &nextState, *apiResp.JSON200, r.data.Client, tenantID, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *HostnameProviderResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_hostname_provider. Please report this issue to the provider developers.",
		)
		return
	}

	var state hostnameProviderResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().DeleteHostnameProviderWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.DeleteHostnameProviderParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete hostname provider binding", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete hostname provider binding", err)
		return
	}
}

func (r *HostnameProviderResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	raw := strings.TrimSpace(req.ID)
	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 1:
		if r.data == nil || strings.TrimSpace(r.data.DefaultTenantID) == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				"Expected <tenant_id>/<binding_id> for optimi_hostname_provider when the provider has no default tenant_id.",
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), raw)...)
	case 2:
		tenantID := strings.TrimSpace(parts[0])
		bindingID := strings.TrimSpace(parts[1])
		if tenantID == "" || bindingID == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				fmt.Sprintf("Invalid import ID %q: expected <tenant_id>/<binding_id>.", req.ID),
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), bindingID)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	default:
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected <tenant_id>/<binding_id> for optimi_hostname_provider, got %q.", req.ID),
		)
	}
}

func upsertHostnameProviderBody(plan hostnameProviderResourceModel) platformapi.UpsertHostnameProviderRequest {
	body := platformapi.UpsertHostnameProviderRequest{
		Hostname:          strings.TrimSpace(plan.Hostname.ValueString()),
		ProviderAccountId: strings.TrimSpace(plan.ProviderAccountID.ValueString()),
	}
	if zone := optionalStringPointer(plan.ProviderZoneID); zone != nil {
		body.ProviderZoneId = zone
	}
	if !plan.Active.IsNull() && !plan.Active.IsUnknown() {
		active := plan.Active.ValueBool()
		body.Active = &active
	}
	return body
}

// setHostnameProviderResourceState fills state from binding and resolves the
// hostname from its inventory row (the binding carries only hostnameId).
// It returns false when a diagnostic was recorded.
func setHostnameProviderResourceState(
	ctx context.Context,
	state *hostnameProviderResourceModel,
	binding platformapi.HostnameProviderBinding,
	apiClient *client.Client,
	tenantID string,
	diags *diag.Diagnostics,
) bool {
	hostResp, err := apiClient.API().GetHostWithResponse(
		ctx,
		binding.HostnameId,
		&platformapi.GetHostParams{XOptimiTenant: tenantHeader(tenantID)},
	)
	if err != nil {
		addAPIErrorDiagnostic(diags, "Unable to resolve hostname for binding", err)
		return false
	}
	if err := client.CheckResponse(hostResp.HTTPResponse, hostResp.Body); err != nil {
		addAPIErrorDiagnostic(diags, "Unable to resolve hostname for binding", err)
		return false
	}
	if hostResp.JSON200 == nil {
		diags.AddError(
			"Unexpected API Response",
			"GET /v1/hosts/{hostId} returned a successful status without a JSON hostname payload.",
		)
		return false
	}

	state.ID = types.StringValue(binding.Id)
	state.Hostname = types.StringValue(hostResp.JSON200.Hostname)
	state.HostnameID = types.StringValue(binding.HostnameId)
	state.ProviderAccountID = types.StringValue(binding.ProviderAccountId)
	state.ProviderZoneID = optionalStringValue(binding.ProviderZoneId)
	state.ProviderZoneName = optionalStringValue(binding.ProviderZoneName)
	state.ProviderCode = optionalStringValue(binding.ProviderCode)
	state.ProviderDisplayName = optionalStringValue(binding.ProviderDisplayName)
	state.ExternalAccountID = optionalStringValue(binding.ExternalAccountId)
	state.Active = types.BoolValue(binding.Active)
	state.CreatedAt = tenantTimeRFC3339Value(binding.CreatedAt)
	state.UpdatedAt = tenantTimeRFC3339Value(binding.UpdatedAt)
	return true
}

func optionalStringPointer(v types.String) *string {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	trimmed := strings.TrimSpace(v.ValueString())
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func optionalStringValue(v *string) types.String {
	if v == nil || strings.TrimSpace(*v) == "" {
		return types.StringNull()
	}
	return types.StringValue(*v)
}
