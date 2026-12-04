package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*LogSourceResource)(nil)
	_ resource.ResourceWithConfigure   = (*LogSourceResource)(nil)
	_ resource.ResourceWithImportState = (*LogSourceResource)(nil)
)

// LogSourceResource manages a tenant log source and exposes its ingest token.
type LogSourceResource struct {
	data *ProviderData
}

type logSourceResourceModel struct {
	ID                types.String `tfsdk:"id"`
	TenantID          types.String `tfsdk:"tenant_id"`
	ProviderAccountID types.String `tfsdk:"provider_account_id"`
	ProviderZoneID    types.String `tfsdk:"provider_zone_id"`
	Name              types.String `tfsdk:"name"`
	Status            types.String `tfsdk:"status"`
	Token             types.String `tfsdk:"token"`
	CreatedAt         types.String `tfsdk:"created_at"`
}

// NewLogSourceResource constructs a new optimi_log_source resource.
func NewLogSourceResource() resource.Resource {
	return &LogSourceResource{}
}

func (r *LogSourceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_log_source"
}

func (r *LogSourceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a tenant log source (`/v1/log-sources`) and exposes its ingest token as a sensitive attribute. The token lives in OpenTofu state only; never commit it. Tenant-scoped resource that requires `X-Optimi-Tenant`. Import with `<tenant_id>/<source_id>` or a bare source UUID when the provider has a default `tenant_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the log source assigned by Optimi Platform.",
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
				MarkdownDescription: "UUID of the tenant provider account that owns the log source. Changing this forces a new resource to be created.",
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
				MarkdownDescription: "Optional provider zone of the account. Omit for an account-level source. The Platform returns the zone name, not the ID; the provider resolves the ID from the account's zones.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Log source name, for example `cloudflare-http-example.com`.",
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"status": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(string(platformapi.LogSourceStatusActive)),
				MarkdownDescription: "Log source status: `active`, `paused` or `disabled`. Defaults to `active`.",
				Validators: []validator.String{
					tenantStringOneOf(
						string(platformapi.LogSourceStatusActive),
						string(platformapi.LogSourceStatusPaused),
						string(platformapi.LogSourceStatusDisabled),
					),
				},
			},
			"token": schema.StringAttribute{
				Computed:            true,
				Sensitive:           true,
				MarkdownDescription: "Ingest bearer token for this log source. Sensitive; kept in OpenTofu state, never in Git.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the log source was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (r *LogSourceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *LogSourceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_log_source. Please report this issue to the provider developers.",
		)
		return
	}
	var plan logSourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body := platformapi.CreateLogSourceRequest{
		ProviderAccountId: strings.TrimSpace(plan.ProviderAccountID.ValueString()),
		Name:              strings.TrimSpace(plan.Name.ValueString()),
	}
	if !plan.ProviderZoneID.IsNull() && !plan.ProviderZoneID.IsUnknown() && plan.ProviderZoneID.ValueString() != "" {
		zone := strings.TrimSpace(plan.ProviderZoneID.ValueString())
		body.ProviderZoneId = &zone
	}
	apiResp, err := r.data.Client.API().CreateLogSourceWithResponse(
		ctx,
		&platformapi.CreateLogSourceParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create log source", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create log source", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError("Unexpected API Response", "POST /v1/log-sources returned a successful status without a JSON log source payload.")
		return
	}
	state, err := r.readState(ctx, tenantID, *apiResp.JSON201, plan.ProviderZoneID.ValueString())
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read log source after create", err)
		return
	}
	if plan.Status.ValueString() != string(platformapi.LogSourceStatusActive) {
		status := platformapi.PatchLogSourceRequestStatus(plan.Status.ValueString())
		patch, err := r.data.Client.API().PatchLogSourceWithResponse(ctx, state.ID.ValueString(),
			&platformapi.PatchLogSourceParams{XOptimiTenant: tenantHeader(tenantID), IdempotencyKey: newIdempotencyKey()},
			platformapi.PatchLogSourceRequest{Status: &status})
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to set log source status", err)
			return
		}
		if err := client.CheckResponse(patch.HTTPResponse, patch.Body); err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to set log source status", err)
			return
		}
		if patch.JSON200 != nil {
			if state, err = r.readState(ctx, tenantID, *patch.JSON200, state.ProviderZoneID.ValueString()); err != nil {
				addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read log source after status update", err)
				return
			}
		}
	}
	state.TenantID = types.StringValue(tenantID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *LogSourceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError("Unconfigured Optimi Provider", "Expected a configured Optimi Platform client before reading optimi_log_source.")
		return
	}
	var state logSourceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	apiResp, err := r.data.Client.API().GetLogSourceWithResponse(ctx, state.ID.ValueString(),
		&platformapi.GetLogSourceParams{XOptimiTenant: tenantHeader(tenantID)})
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read log source", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read log source", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError("Unexpected API Response", "GET /v1/log-sources/{sourceId} returned a successful status without a JSON log source payload.")
		return
	}
	next, err := r.readState(ctx, tenantID, *apiResp.JSON200, state.ProviderZoneID.ValueString())
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read log source token", err)
		return
	}
	if next.ProviderZoneID.IsNull() || next.ProviderZoneID.ValueString() == "" {
		next.ProviderZoneID = state.ProviderZoneID
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *LogSourceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError("Unconfigured Optimi Provider", "Expected a configured Optimi Platform client before updating optimi_log_source.")
		return
	}
	var plan, state logSourceResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body := platformapi.PatchLogSourceRequest{}
	if !plan.Name.Equal(state.Name) {
		name := strings.TrimSpace(plan.Name.ValueString())
		body.Name = &name
	}
	if !plan.Status.Equal(state.Status) {
		status := platformapi.PatchLogSourceRequestStatus(plan.Status.ValueString())
		body.Status = &status
	}
	if body.Name == nil && body.Status == nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	apiResp, err := r.data.Client.API().PatchLogSourceWithResponse(ctx, state.ID.ValueString(),
		&platformapi.PatchLogSourceParams{XOptimiTenant: tenantHeader(tenantID), IdempotencyKey: newIdempotencyKey()}, body)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update log source", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update log source", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError("Unexpected API Response", "PATCH /v1/log-sources/{sourceId} returned a successful status without a JSON log source payload.")
		return
	}
	next, err := r.readState(ctx, tenantID, *apiResp.JSON200, plan.ProviderZoneID.ValueString())
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read log source after update", err)
		return
	}
	next.TenantID = types.StringValue(tenantID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &next)...)
}

func (r *LogSourceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError("Unconfigured Optimi Provider", "Expected a configured Optimi Platform client before deleting optimi_log_source.")
		return
	}
	var state logSourceResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	apiResp, err := r.data.Client.API().DeleteLogSourceWithResponse(ctx, state.ID.ValueString(),
		&platformapi.DeleteLogSourceParams{XOptimiTenant: tenantHeader(tenantID), IdempotencyKey: newIdempotencyKey()})
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete log source", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete log source", err)
	}
}

func (r *LogSourceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	raw := strings.TrimSpace(req.ID)
	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 1:
		if r.data == nil || strings.TrimSpace(r.data.DefaultTenantID) == "" {
			resp.Diagnostics.AddError("Invalid Import ID", "Expected <tenant_id>/<source_id> for optimi_log_source when the provider has no default tenant_id.")
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), raw)...)
	case 2:
		tenantID, sourceID := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if tenantID == "" || sourceID == "" {
			resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Invalid import ID %q: expected <tenant_id>/<source_id>.", req.ID))
			return
		}
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), sourceID)...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	default:
		resp.Diagnostics.AddError("Invalid Import ID", fmt.Sprintf("Expected <tenant_id>/<source_id> for optimi_log_source, got %q.", req.ID))
	}
}

func (r *LogSourceResource) readState(ctx context.Context, tenantID string, source platformapi.LogSource, knownZone string) (logSourceResourceModel, error) {
	tokenResp, err := r.data.Client.API().GetLogSourceTokenWithResponse(ctx, source.Id,
		&platformapi.GetLogSourceTokenParams{XOptimiTenant: tenantHeader(tenantID)})
	if err != nil {
		return logSourceResourceModel{}, err
	}
	if err := client.CheckResponse(tokenResp.HTTPResponse, tokenResp.Body); err != nil {
		return logSourceResourceModel{}, err
	}
	if tokenResp.JSON200 == nil {
		return logSourceResourceModel{}, fmt.Errorf("GET /v1/log-sources/{sourceId}/token returned no token")
	}
	state := logSourceResourceModel{
		ID:                types.StringValue(source.Id),
		TenantID:          types.StringValue(tenantID),
		ProviderAccountID: types.StringValue(source.ProviderAccountId),
		Name:              types.StringValue(source.Name),
		Status:            types.StringValue(string(source.Status)),
		Token:             types.StringValue(tokenResp.JSON200.Token),
		ProviderZoneID:    types.StringValue(knownZone),
	}
	if source.CreatedAt != nil {
		state.CreatedAt = types.StringValue(source.CreatedAt.UTC().Format(time.RFC3339))
	} else {
		state.CreatedAt = types.StringNull()
	}
	if state.ProviderZoneID.ValueString() == "" && source.ZoneName != nil && *source.ZoneName != "" {
		zones, err := r.data.Client.API().ListProviderZonesWithResponse(ctx, source.ProviderAccountId,
			&platformapi.ListProviderZonesParams{XOptimiTenant: tenantHeader(tenantID)})
		if err == nil && zones.JSON200 != nil {
			for _, zone := range zones.JSON200.Items {
				if zone.ZoneName != nil && *zone.ZoneName == *source.ZoneName {
					state.ProviderZoneID = types.StringValue(zone.Id)
					break
				}
			}
		}
	}
	if state.ProviderZoneID.ValueString() == "" {
		state.ProviderZoneID = types.StringNull()
	}
	return state, nil
}
