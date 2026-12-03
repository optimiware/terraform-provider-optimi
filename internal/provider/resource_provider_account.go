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
	_ resource.Resource                = (*ProviderAccountResource)(nil)
	_ resource.ResourceWithConfigure   = (*ProviderAccountResource)(nil)
	_ resource.ResourceWithImportState = (*ProviderAccountResource)(nil)
)

// ProviderAccountResource manages a tenant provider account.
type ProviderAccountResource struct {
	data *ProviderData
}

type providerAccountResourceModel struct {
	ID                types.String `tfsdk:"id"`
	TenantID          types.String `tfsdk:"tenant_id"`
	ProviderID        types.String `tfsdk:"provider_id"`
	ExternalAccountID types.String `tfsdk:"external_account_id"`
	Active            types.Bool   `tfsdk:"active"`
}

// NewProviderAccountResource constructs a new optimi_provider_account resource.
func NewProviderAccountResource() resource.Resource {
	return &ProviderAccountResource{}
}

func (r *ProviderAccountResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_provider_account"
}

func (r *ProviderAccountResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a tenant provider account (`/v1/provider-accounts`). The provider and external account ID are immutable; only `active` can be updated. Tenant-scoped resource that requires `X-Optimi-Tenant`. Import with `<tenant_id>/<account_id>` or a bare account UUID when the provider has a default `tenant_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the provider account assigned by Optimi Platform.",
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
			"provider_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "UUID of the provider in the Optimi provider registry (`cloudflare`, `fastly` or `cdnetworks`). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"external_account_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Provider-native account identifier, for example the Cloudflare account ID. Changing this forces a new resource to be created.",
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
				MarkdownDescription: "Whether the provider account is active. Defaults to `true`. Deleting an account cascades to its zones and log sources.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (r *ProviderAccountResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *ProviderAccountResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_provider_account. Please report this issue to the provider developers.",
		)
		return
	}

	var plan providerAccountResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().CreateProviderAccountWithResponse(
		ctx,
		&platformapi.CreateProviderAccountParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.CreateProviderAccountRequest{
			ProviderId:        strings.TrimSpace(plan.ProviderID.ValueString()),
			ExternalAccountId: strings.TrimSpace(plan.ExternalAccountID.ValueString()),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create provider account", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create provider account", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"POST /v1/provider-accounts returned a successful status without a JSON account payload.",
		)
		return
	}

	state := providerAccountResourceModel{TenantID: types.StringValue(tenantID)}
	populateProviderAccountState(&state, *apiResp.JSON201)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *ProviderAccountResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_provider_account. Please report this issue to the provider developers.",
		)
		return
	}

	var state providerAccountResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().GetProviderAccountWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.GetProviderAccountParams{XOptimiTenant: tenantHeader(tenantID)},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read provider account", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read provider account", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/provider-accounts/{accountId} returned a successful status without a JSON account payload.",
		)
		return
	}

	nextState := providerAccountResourceModel{TenantID: types.StringValue(tenantID)}
	populateProviderAccountState(&nextState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *ProviderAccountResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_provider_account. Please report this issue to the provider developers.",
		)
		return
	}

	var plan providerAccountResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state providerAccountResourceModel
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

	apiResp, err := r.data.Client.API().PatchProviderAccountWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchProviderAccountParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PatchProviderAccountRequest{Active: &active},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update provider account", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update provider account", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"PATCH /v1/provider-accounts/{accountId} returned a successful status without a JSON account payload.",
		)
		return
	}

	nextState := providerAccountResourceModel{TenantID: types.StringValue(tenantID)}
	populateProviderAccountState(&nextState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *ProviderAccountResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_provider_account. Please report this issue to the provider developers.",
		)
		return
	}

	var state providerAccountResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().DeleteProviderAccountWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.DeleteProviderAccountParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete provider account", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete provider account", err)
		return
	}
}

func (r *ProviderAccountResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	raw := strings.TrimSpace(req.ID)
	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 1:
		if r.data == nil || strings.TrimSpace(r.data.DefaultTenantID) == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				"Expected <tenant_id>/<account_id> for optimi_provider_account when the provider has no default tenant_id.",
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), raw)...)
	case 2:
		tenantID := strings.TrimSpace(parts[0])
		accountID := strings.TrimSpace(parts[1])
		if tenantID == "" || accountID == "" {
			resp.Diagnostics.AddError(
				"Invalid Import ID",
				fmt.Sprintf("Invalid import ID %q: expected <tenant_id>/<account_id>.", req.ID),
			)
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), accountID)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	default:
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected <tenant_id>/<account_id> for optimi_provider_account, got %q.", req.ID),
		)
	}
}

func populateProviderAccountState(state *providerAccountResourceModel, account platformapi.ProviderAccount) {
	state.ID = types.StringValue(account.Id)
	state.ProviderID = types.StringValue(account.ProviderId)
	state.ExternalAccountID = types.StringValue(account.ExternalAccountId)
	state.Active = types.BoolValue(account.Active)
}
