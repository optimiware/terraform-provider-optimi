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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*HostResource)(nil)
	_ resource.ResourceWithConfigure   = (*HostResource)(nil)
	_ resource.ResourceWithImportState = (*HostResource)(nil)
)

// HostResource manages a tenant hostname inventory row.
type HostResource struct {
	data *ProviderData
}

type hostResourceModel struct {
	ID                    types.String `tfsdk:"id"`
	TenantID              types.String `tfsdk:"tenant_id"`
	Hostname              types.String `tfsdk:"hostname"`
	Active                types.Bool   `tfsdk:"active"`
	RoutingConfigured     types.Bool   `tfsdk:"routing_configured"`
	BindingCount          types.Int64  `tfsdk:"binding_count"`
	FirstSeen             types.String `tfsdk:"first_seen"`
	LastSeen              types.String `tfsdk:"last_seen"`
	Requests              types.Int64  `tfsdk:"requests"`
	CreatedAt             types.String `tfsdk:"created_at"`
	CertificateApprovedAt types.String `tfsdk:"certificate_approved_at"`
}

// NewHostResource constructs a new optimi_host resource.
func NewHostResource() resource.Resource {
	return &HostResource{}
}

func (r *HostResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_host"
}

func (r *HostResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		DeprecationMessage:  "Hostnames are runtime inventory, not Terraform configuration (ADR 0003). Use optimi_provider_account and optimi_provider_zone.",
		MarkdownDescription: "Manages a tenant hostname inventory row (`/v1/hosts`). The hostname is immutable in Optimi Platform; only `active` can be updated. Tenant-scoped resource that requires `X-Optimi-Tenant`. Import with `<tenant_id>/<host_id>` or a bare host UUID when the provider has a default `tenant_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the hostname row assigned by Optimi Platform.",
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
				MarkdownDescription: "Exact DNS hostname (lowercase, no URL, port, or wildcard). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"active": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Whether the hostname is active. Defaults to `true`.",
			},
			"routing_configured": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether an active binding and provider account route this hostname. Does not verify provider credentials.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"binding_count": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of provider bindings attached to this hostname.",
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
			},
			"first_seen": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the hostname was first observed, when known.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"last_seen": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the hostname was last observed, when known.",
			},
			"requests": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Observed request count for the hostname, when known.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the hostname row was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"certificate_approved_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Operator approval timestamp for HTTP-01 certificate issuance. Absence means enrollment is gated.",
			},
		},
	}
}

func (r *HostResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *HostResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_host. Please report this issue to the provider developers.",
		)
		return
	}

	var plan hostResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().CreateHostWithResponse(
		ctx,
		&platformapi.CreateHostParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.CreateHostRequest{
			Hostname: strings.TrimSpace(plan.Hostname.ValueString()),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create hostname", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create hostname", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"POST /v1/hosts returned a successful status without a JSON hostname payload.",
		)
		return
	}

	state := hostResourceModel{TenantID: types.StringValue(tenantID)}
	populateHostResourceState(&state, *apiResp.JSON201)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *HostResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_host. Please report this issue to the provider developers.",
		)
		return
	}

	var state hostResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().GetHostWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.GetHostParams{XOptimiTenant: tenantHeader(tenantID)},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read hostname", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read hostname", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/hosts/{hostId} returned a successful status without a JSON hostname payload.",
		)
		return
	}

	nextState := hostResourceModel{TenantID: types.StringValue(tenantID)}
	populateHostResourceState(&nextState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *HostResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_host. Please report this issue to the provider developers.",
		)
		return
	}

	var plan hostResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state hostResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if plan.Active.Equal(state.Active) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	active := plan.Active.ValueBool()

	apiResp, err := r.data.Client.API().PatchHostWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchHostParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PatchHostRequest{Active: &active},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update hostname", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update hostname", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"PATCH /v1/hosts/{hostId} returned a successful status without a JSON hostname payload.",
		)
		return
	}

	nextState := hostResourceModel{TenantID: types.StringValue(tenantID)}
	populateHostResourceState(&nextState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *HostResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_host. Please report this issue to the provider developers.",
		)
		return
	}

	var state hostResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().DeleteHostWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.DeleteHostParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete hostname", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete hostname", err)
		return
	}
}

func (r *HostResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	raw := strings.TrimSpace(req.ID)
	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 1:
		if r.data == nil || strings.TrimSpace(r.data.DefaultTenantID) == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				"Expected <tenant_id>/<host_id> for optimi_host when the provider has no default tenant_id.",
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), raw)...)
	case 2:
		tenantID := strings.TrimSpace(parts[0])
		hostID := strings.TrimSpace(parts[1])
		if tenantID == "" || hostID == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				fmt.Sprintf("Invalid import ID %q: expected <tenant_id>/<host_id>.", req.ID),
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), hostID)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	default:
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected <tenant_id>/<host_id> for optimi_host, got %q.", req.ID),
		)
	}
}

func populateHostResourceState(state *hostResourceModel, host platformapi.Host) {
	state.ID = types.StringValue(host.Id)
	state.Hostname = types.StringValue(host.Hostname)
	state.Active = types.BoolValue(host.Active)
	state.RoutingConfigured = boolPointerValue(host.RoutingConfigured)
	state.BindingCount = intPointerValue(host.BindingCount)
	state.FirstSeen = tenantTimeRFC3339Value(host.FirstSeen)
	state.LastSeen = tenantTimeRFC3339Value(host.LastSeen)
	state.Requests = requestsValue(host.Requests)
	state.CreatedAt = tenantTimeRFC3339Value(host.CreatedAt)
	state.CertificateApprovedAt = tenantTimeRFC3339Value(host.CertificateApprovedAt)
}

func boolPointerValue(v *bool) types.Bool {
	if v == nil {
		return types.BoolNull()
	}
	return types.BoolValue(*v)
}

func intPointerValue(v *int) types.Int64 {
	if v == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*v))
}

func requestsValue(v *int64) types.Int64 {
	if v == nil {
		return types.Int64Null()
	}
	return types.Int64Value(*v)
}
