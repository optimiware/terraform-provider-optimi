package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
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

const (
	memberDisplayNameMinLength = 1
	memberDisplayNameMaxLength = 200
)

var (
	_ resource.Resource                = (*MemberResource)(nil)
	_ resource.ResourceWithConfigure   = (*MemberResource)(nil)
	_ resource.ResourceWithImportState = (*MemberResource)(nil)
)

// MemberResource manages an existing Optimi Platform tenant membership.
type MemberResource struct {
	data *ProviderData
}

type memberResourceModel struct {
	ID               types.String `tfsdk:"id"`
	TenantID         types.String `tfsdk:"tenant_id"`
	MemberID         types.String `tfsdk:"member_id"`
	DisplayName      types.String `tfsdk:"display_name"`
	Active           types.Bool   `tfsdk:"active"`
	Roles            types.Set    `tfsdk:"roles"`
	RemoveOnDestroy  types.Bool   `tfsdk:"remove_on_destroy"`
	UserID           types.String `tfsdk:"user_id"`
	Email            types.String `tfsdk:"email"`
	Origin           types.String `tfsdk:"origin"`
	Status           types.String `tfsdk:"status"`
	CreatedAt        types.String `tfsdk:"created_at"`
	FeatureOverrides types.Int64  `tfsdk:"feature_overrides"`
}

// NewMemberResource constructs a new optimi_member resource.
func NewMemberResource() resource.Resource {
	return &MemberResource{}
}

func (r *MemberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member"
}

func (r *MemberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an existing tenant membership in Optimi Platform (`GET /v1/members/{memberId}`, `PATCH /v1/members/{memberId}`, `DELETE /v1/members/{memberId}`). Memberships are created via invitations or SSO rather than `POST /v1/members`. Omit `roles` if you manage role assignments granularly with `optimi_member_role`. Tenant-scoped resource that requires `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite identifier in the form `<tenant_id>/<member_id>`.",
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
				MarkdownDescription: "UUID of the existing tenant membership to manage. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
			"display_name": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Human-readable display name of the member (1–200 characters). When omitted, the current server value is preserved.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringRuneLengthValidator{
						min:     memberDisplayNameMinLength,
						max:     memberDisplayNameMaxLength,
						trimmed: true,
					},
				},
			},
			"active": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Whether the membership is active. Deactivating the last active customer administrator is rejected with `409 last_admin`.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
			"roles": schema.SetAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "Optional authoritative set of customer role names assigned to the member. When omitted (`null`), role assignments are left untouched so `optimi_member_role` can manage roles independently without conflict.",
			},
			"remove_on_destroy": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Client-only lifecycle setting controlling destroy behavior. When `true`, destroying this resource calls `DELETE /v1/members/{memberId}` to remove the member from the tenant. When `false` (default), the membership is removed only from OpenTofu/Terraform state with a warning diagnostic.",
			},
			"user_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique Optimi Platform user UUID for this member.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"email": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Email address of the member, if available.",
			},
			"origin": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Membership provenance (`domain`, `invite`, `provisioned`, or `staff`).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Membership status (`active` or `pending`).",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the membership was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"feature_overrides": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of features explicitly allowed or denied for this member.",
			},
		},
	}
}

func (r *MemberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *MemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_member. Please report this issue to the provider developers.",
		)
		return
	}

	var plan memberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(plan.MemberID.ValueString())

	var patchBody platformapi.PatchMemberJSONRequestBody
	needsPatch := false

	if !plan.DisplayName.IsNull() && !plan.DisplayName.IsUnknown() {
		v := plan.DisplayName.ValueString()
		patchBody.DisplayName = &v
		needsPatch = true
	}
	if !plan.Active.IsNull() && !plan.Active.IsUnknown() {
		v := plan.Active.ValueBool()
		patchBody.Active = &v
		needsPatch = true
	}

	manageRoles := !plan.Roles.IsNull() && !plan.Roles.IsUnknown()
	if manageRoles {
		roles := stringSetToSortedSlice(ctx, plan.Roles, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		patchBody.Roles = &roles
		needsPatch = true
	}

	var member platformapi.Member
	if needsPatch {
		patchResp, err := r.data.Client.API().PatchMemberWithResponse(
			ctx,
			memberID,
			&platformapi.PatchMemberParams{
				XOptimiTenant:  tenantHeader(tenantID),
				IdempotencyKey: newIdempotencyKey(),
			},
			patchBody,
		)
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to adopt and update tenant member", err)
			return
		}
		if err := client.CheckResponse(patchResp.HTTPResponse, patchResp.Body); err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to adopt and update tenant member", err)
			return
		}
		if patchResp.JSON200 == nil {
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				"PATCH /v1/members/{memberId} returned a successful status without a JSON member payload.",
			)
			return
		}
		member = *patchResp.JSON200
	} else {
		getResp, err := r.data.Client.API().GetMemberWithResponse(
			ctx,
			memberID,
			&platformapi.GetMemberParams{
				XOptimiTenant: tenantHeader(tenantID),
			},
		)
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant member", err)
			return
		}
		if err := client.CheckResponse(getResp.HTTPResponse, getResp.Body); err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant member", err)
			return
		}
		if getResp.JSON200 == nil {
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				"GET /v1/members/{memberId} returned a successful status without a JSON member payload.",
			)
			return
		}
		member = *getResp.JSON200
	}

	state := memberResourceModel{
		RemoveOnDestroy: plan.RemoveOnDestroy,
	}
	populateMemberResourceState(ctx, &state, tenantID, member, manageRoles, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *MemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_member. Please report this issue to the provider developers.",
		)
		return
	}

	var state memberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(state.MemberID.ValueString())

	apiResp, err := r.data.Client.API().GetMemberWithResponse(
		ctx,
		memberID,
		&platformapi.GetMemberParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant member", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant member", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/members/{memberId} returned a successful status without a JSON member payload.",
		)
		return
	}

	manageRoles := !state.Roles.IsNull() && !state.Roles.IsUnknown()
	nextState := memberResourceModel{
		RemoveOnDestroy: state.RemoveOnDestroy,
	}
	populateMemberResourceState(ctx, &nextState, tenantID, *apiResp.JSON200, manageRoles, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *MemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_member. Please report this issue to the provider developers.",
		)
		return
	}

	var plan memberResourceModel
	var priorState memberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &priorState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(priorState.MemberID.ValueString())

	var patchBody platformapi.PatchMemberJSONRequestBody
	hasAPIChange := false

	if !plan.DisplayName.IsNull() && !plan.DisplayName.IsUnknown() && !plan.DisplayName.Equal(priorState.DisplayName) {
		v := plan.DisplayName.ValueString()
		patchBody.DisplayName = &v
		hasAPIChange = true
	}
	if !plan.Active.IsNull() && !plan.Active.IsUnknown() && !plan.Active.Equal(priorState.Active) {
		v := plan.Active.ValueBool()
		patchBody.Active = &v
		hasAPIChange = true
	}

	manageRoles := !plan.Roles.IsNull() && !plan.Roles.IsUnknown()
	if manageRoles && !plan.Roles.Equal(priorState.Roles) {
		roles := stringSetToSortedSlice(ctx, plan.Roles, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		patchBody.Roles = &roles
		hasAPIChange = true
	}

	if !hasAPIChange {
		newState := priorState
		newState.RemoveOnDestroy = plan.RemoveOnDestroy
		if !manageRoles {
			newState.Roles = types.SetNull(types.StringType)
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
		return
	}

	patchResp, err := r.data.Client.API().PatchMemberWithResponse(
		ctx,
		memberID,
		&platformapi.PatchMemberParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		patchBody,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant member", err)
		return
	}
	if err := client.CheckResponse(patchResp.HTTPResponse, patchResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant member", err)
		return
	}
	if patchResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"PATCH /v1/members/{memberId} returned a successful status without a JSON member payload.",
		)
		return
	}

	newState := memberResourceModel{
		RemoveOnDestroy: plan.RemoveOnDestroy,
	}
	populateMemberResourceState(ctx, &newState, tenantID, *patchResp.JSON200, manageRoles, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

func (r *MemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_member. Please report this issue to the provider developers.",
		)
		return
	}

	var state memberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	removeOnDestroy := !state.RemoveOnDestroy.IsNull() && !state.RemoveOnDestroy.IsUnknown() && state.RemoveOnDestroy.ValueBool()
	if !removeOnDestroy {
		resp.Diagnostics.AddWarning(
			"Member Removed From State Without Deleting Membership",
			fmt.Sprintf(
				"Tenant member %q in tenant %q was removed from OpenTofu/Terraform state without calling DELETE /v1/members/{memberId} because remove_on_destroy is false.",
				state.MemberID.ValueString(),
				state.TenantID.ValueString(),
			),
		)
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(state.MemberID.ValueString())

	apiResp, err := r.data.Client.API().DeleteMemberWithResponse(
		ctx,
		memberID,
		&platformapi.DeleteMemberParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete tenant member", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete tenant member", err)
		return
	}
}

func (r *MemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := parseCompositeID(req.ID, 2)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected composite import ID <tenant_id>/<member_id> for optimi_member: %v", err),
		)
		return
	}

	tenantID, memberID := parts[0], parts[1]
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), formatCompositeID(tenantID, memberID))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("member_id"), memberID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("remove_on_destroy"), false)...)
}

func populateMemberResourceState(
	ctx context.Context,
	state *memberResourceModel,
	tenantID string,
	member platformapi.Member,
	manageRoles bool,
	diags *diag.Diagnostics,
) {
	state.ID = types.StringValue(formatCompositeID(tenantID, member.Id))
	state.TenantID = types.StringValue(tenantID)
	state.MemberID = types.StringValue(member.Id)
	state.DisplayName = memberOptionalStringValue(member.DisplayName)
	state.Active = types.BoolValue(member.Active)
	if manageRoles {
		state.Roles = sortedSliceToStringSet(ctx, member.Roles, diags)
	} else {
		state.Roles = types.SetNull(types.StringType)
	}
	state.UserID = types.StringValue(member.UserId)
	state.Email = memberOptionalStringValue(member.Email)
	state.Origin = memberOptionalStringValue(member.Origin)
	state.Status = memberStatusStringValue(member.Status)
	state.CreatedAt = memberTimeRFC3339Value(member.CreatedAt)
	state.FeatureOverrides = memberOptionalInt64Value(member.FeatureOverrides)
}

func memberOptionalStringValue(v *string) types.String {
	if v == nil || *v == "" {
		return types.StringNull()
	}
	return types.StringValue(*v)
}

func memberStatusStringValue(v *platformapi.MemberStatus) types.String {
	if v == nil || *v == "" {
		return types.StringNull()
	}
	return types.StringValue(string(*v))
}

func memberTimeRFC3339Value(t *time.Time) types.String {
	if t == nil || t.IsZero() {
		return types.StringNull()
	}
	return types.StringValue(t.UTC().Format(time.RFC3339))
}

func memberOptionalInt64Value(v *int) types.Int64 {
	if v == nil {
		return types.Int64Null()
	}
	return types.Int64Value(int64(*v))
}

// memberIDSegmentValidator validates that a non-empty identifier segment does
// not contain whitespace-only text or '/' delimiters used in composite IDs.
type memberIDSegmentValidator struct{}

func (v memberIDSegmentValidator) Description(_ context.Context) string {
	return "value must be non-empty and must not contain '/'"
}

func (v memberIDSegmentValidator) MarkdownDescription(_ context.Context) string {
	return "value must be non-empty and must not contain `/`"
}

func (v memberIDSegmentValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueString()
	if strings.TrimSpace(val) == "" {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Attribute Value",
			fmt.Sprintf("Attribute %s must not be empty or whitespace-only.", req.Path),
		)
		return
	}
	if strings.Contains(val, "/") {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Attribute Value",
			fmt.Sprintf("Attribute %s must not contain '/' (got %q).", req.Path, val),
		)
	}
}
