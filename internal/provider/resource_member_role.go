package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*MemberRoleResource)(nil)
	_ resource.ResourceWithConfigure   = (*MemberRoleResource)(nil)
	_ resource.ResourceWithImportState = (*MemberRoleResource)(nil)
)

// MemberRoleResource manages a single customer role assignment for a tenant member.
type MemberRoleResource struct {
	data *ProviderData
}

type memberRoleResourceModel struct {
	ID       types.String `tfsdk:"id"`
	TenantID types.String `tfsdk:"tenant_id"`
	MemberID types.String `tfsdk:"member_id"`
	Role     types.String `tfsdk:"role"`
}

// NewMemberRoleResource constructs a new optimi_member_role resource.
func NewMemberRoleResource() resource.Resource {
	return &MemberRoleResource{}
}

func (r *MemberRoleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member_role"
}

func (r *MemberRoleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Assigns a single customer role to a tenant member (`PUT /v1/members/{memberId}/roles/{role}`, `DELETE /v1/members/{memberId}/roles/{role}`). Use this resource instead of `optimi_member.roles` when role assignments are managed independently across modules. Tenant-scoped resource that requires `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite identifier in the form `<tenant_id>/<member_id>/<role>`.",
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
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
			"member_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "UUID of the tenant member receiving the role assignment. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
			"role": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Customer role name to assign (for example `customer-admin`, `customer-viewer`, or a custom customer role key). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
		},
	}
}

func (r *MemberRoleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *MemberRoleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_member_role. Please report this issue to the provider developers.",
		)
		return
	}

	var plan memberRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(plan.MemberID.ValueString())
	roleName := strings.TrimSpace(plan.Role.ValueString())

	apiResp, err := r.data.Client.API().PutMemberRoleWithResponse(
		ctx,
		memberID,
		roleName,
		&platformapi.PutMemberRoleParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to assign member role", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to assign member role", err)
		return
	}

	state := memberRoleResourceModel{
		ID:       types.StringValue(formatCompositeID(tenantID, memberID, roleName)),
		TenantID: types.StringValue(tenantID),
		MemberID: types.StringValue(memberID),
		Role:     types.StringValue(roleName),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *MemberRoleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_member_role. Please report this issue to the provider developers.",
		)
		return
	}

	var state memberRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(state.MemberID.ValueString())
	roleName := strings.TrimSpace(state.Role.ValueString())

	apiResp, err := r.data.Client.API().GetMemberWithResponse(
		ctx,
		memberID,
		&platformapi.GetMemberParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read member role assignment", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read member role assignment", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/members/{memberId} returned a successful status without a JSON member payload.",
		)
		return
	}

	if !slices.Contains(apiResp.JSON200.Roles, roleName) {
		resp.State.RemoveResource(ctx)
		return
	}

	nextState := memberRoleResourceModel{
		ID:       types.StringValue(formatCompositeID(tenantID, memberID, roleName)),
		TenantID: types.StringValue(tenantID),
		MemberID: types.StringValue(memberID),
		Role:     types.StringValue(roleName),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *MemberRoleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// All configurable attributes require replacement, so Update is a no-op.
	var plan memberRoleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *MemberRoleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_member_role. Please report this issue to the provider developers.",
		)
		return
	}

	var state memberRoleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(state.MemberID.ValueString())
	roleName := strings.TrimSpace(state.Role.ValueString())

	apiResp, err := r.data.Client.API().DeleteMemberRoleWithResponse(
		ctx,
		memberID,
		roleName,
		&platformapi.DeleteMemberRoleParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to remove member role", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to remove member role", err)
		return
	}
}

func (r *MemberRoleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := parseCompositeID(req.ID, 3)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected composite import ID <tenant_id>/<member_id>/<role> for optimi_member_role: %v", err),
		)
		return
	}

	tenantID, memberID, roleName := parts[0], parts[1], parts[2]
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), formatCompositeID(tenantID, memberID, roleName))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("member_id"), memberID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("role"), roleName)...)
}
