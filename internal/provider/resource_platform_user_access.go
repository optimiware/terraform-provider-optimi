package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*PlatformUserAccessResource)(nil)
	_ resource.ResourceWithConfigure   = (*PlatformUserAccessResource)(nil)
	_ resource.ResourceWithImportState = (*PlatformUserAccessResource)(nil)
)

// PlatformUserAccessResource atomically manages a platform user's account status,
// directory-wide staff roles, and Staff-access tenant assignments.
type PlatformUserAccessResource struct {
	data *ProviderData
}

type platformUserAccessResourceModel struct {
	UserID          types.String `tfsdk:"user_id"`
	Active          types.Bool   `tfsdk:"active"`
	StaffRoles      types.Set    `tfsdk:"staff_roles"`
	StaffTenantIDs  types.Set    `tfsdk:"staff_tenant_ids"`
	AuditReason     types.String `tfsdk:"audit_reason"`
	RevokeOnDestroy types.Bool   `tfsdk:"revoke_on_destroy"`
	AccessVersion   types.Int64  `tfsdk:"access_version"`
	Email           types.String `tfsdk:"email"`
	DisplayName     types.String `tfsdk:"display_name"`
	ReachAll        types.Bool   `tfsdk:"reach_all"`
}

// NewPlatformUserAccessResource constructs a new optimi_platform_user_access resource.
func NewPlatformUserAccessResource() resource.Resource {
	return &PlatformUserAccessResource{}
}

func (r *PlatformUserAccessResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_platform_user_access"
}

func (r *PlatformUserAccessResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Atomically manages an Optimi Platform user's account status (`active`), directory-wide `staff_roles`, and Staff-access customer tenant assignments (`staff_tenant_ids`) via `PATCH /v1/platform/users/{userId}`. Requires `platform:admin:access` with platform-wide reach. Installation-wide resource that omits `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"user_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Immutable UUID of the platform user to manage. Changing this forces a new resource to be created.",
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
				MarkdownDescription: "Whether the user account is active (`true`, default) or suspended (`false`). Suspending preserves grants while blocking access across the platform.",
			},
			"staff_roles": schema.SetAttribute{
				ElementType:         types.StringType,
				Required:            true,
				MarkdownDescription: "Complete set of directory-wide staff roles assigned to the user. Set to `[]` to grant no staff roles (which also removes Staff-access memberships).",
			},
			"staff_tenant_ids": schema.SetAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				Computed:            true,
				Default:             setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
				MarkdownDescription: "Complete set of customer tenant UUIDs where the user holds role-less Staff access (`origin = \"staff\"`). Defaults to `[]`. Non-empty assignments require at least one staff role and cannot target tenants where the user already holds a customer membership.",
			},
			"audit_reason": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional audit reason (3–500 characters) attached to create, update, and destroy requests. Overrides the provider's `audit_reason` when set.",
				Validators: []validator.String{
					auditReasonValidator{},
				},
			},
			"revoke_on_destroy": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Client-only lifecycle setting controlling destroy behavior. When `true` (default), destroying this resource calls `PATCH /v1/platform/users/{userId}` with `staffRoles = []` and `staffTenantIds = []` while leaving `active` unchanged. When `false`, the resource is removed from state without calling the Optimi Platform API.",
			},
			"access_version": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Optimistic concurrency version maintained by Optimi Platform. Advances on every access mutation and is sent as `expectedVersion`.",
			},
			"email": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Email address of the platform user.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"display_name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Human-readable display name of the platform user.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"reach_all": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether one of the user's staff roles grants read access to every customer tenant.",
			},
		},
	}
}

func (r *PlatformUserAccessResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *PlatformUserAccessResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_platform_user_access. Please report this issue to the provider developers.",
		)
		return
	}

	var plan platformUserAccessResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	userID := strings.TrimSpace(plan.UserID.ValueString())
	reason := resolveAuditReason(plan.AuditReason, r.data, path.Root("audit_reason"), &resp.Diagnostics)
	staffRoles := stringSetToSortedSlice(ctx, plan.StaffRoles, &resp.Diagnostics)
	staffTenantIDs := stringSetToSortedSlice(ctx, plan.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if staffRoles == nil {
		staffRoles = []string{}
	}
	if staffTenantIDs == nil {
		staffTenantIDs = []string{}
	}

	// Read the current user first to obtain the authoritative accessVersion for expectedVersion.
	getResp, err := r.data.Client.API().GetPlatformUserWithResponse(ctx, userID)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user before applying access", err)
		return
	}
	if err := client.CheckResponse(getResp.HTTPResponse, getResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user before applying access", err)
		return
	}
	if getResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"GET /v1/platform/users/{userId} returned a successful status without a JSON user object.",
		)
		return
	}
	if getResp.JSON200.AccessVersion < 1 {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			fmt.Sprintf("GET /v1/platform/users/%s returned an invalid accessVersion (%d).", userID, getResp.JSON200.AccessVersion),
		)
		return
	}

	active := plan.Active.ValueBool()
	body := platformapi.PatchPlatformUserJSONRequestBody{
		ExpectedVersion: getResp.JSON200.AccessVersion,
		Active:          &active,
		StaffRoles:      &staffRoles,
		StaffTenantIds:  &staffTenantIDs,
		Reason:          reason,
	}

	patchResp, err := r.data.Client.API().PatchPlatformUserWithResponse(ctx, userID, body)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to apply Optimi platform user access", err)
		return
	}
	if err := client.CheckResponse(patchResp.HTTPResponse, patchResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to apply Optimi platform user access", err)
		return
	}
	if patchResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"PATCH /v1/platform/users/{userId} returned a successful status without a JSON user object.",
		)
		return
	}

	state := mapPlatformUserToAccessResourceModel(ctx, *patchResp.JSON200, plan.AuditReason, plan.RevokeOnDestroy, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *PlatformUserAccessResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_platform_user_access. Please report this issue to the provider developers.",
		)
		return
	}

	var state platformUserAccessResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().GetPlatformUserWithResponse(ctx, state.UserID.ValueString())
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user access", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user access", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"GET /v1/platform/users/{userId} returned a successful status without a JSON user object.",
		)
		return
	}

	nextState := mapPlatformUserToAccessResourceModel(ctx, *apiResp.JSON200, state.AuditReason, state.RevokeOnDestroy, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *PlatformUserAccessResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_platform_user_access. Please report this issue to the provider developers.",
		)
		return
	}

	var plan platformUserAccessResourceModel
	var priorState platformUserAccessResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &priorState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	activeChanged := !plan.Active.Equal(priorState.Active)
	rolesChanged := !plan.StaffRoles.Equal(priorState.StaffRoles)
	tenantsChanged := !plan.StaffTenantIDs.Equal(priorState.StaffTenantIDs)

	if !activeChanged && !rolesChanged && !tenantsChanged {
		// Only client-side settings (revoke_on_destroy and/or audit_reason) changed.
		nextState := priorState
		nextState.AuditReason = plan.AuditReason
		nextState.RevokeOnDestroy = plan.RevokeOnDestroy
		resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
		return
	}

	if priorState.AccessVersion.IsNull() || priorState.AccessVersion.IsUnknown() || priorState.AccessVersion.ValueInt64() < 1 {
		resp.Diagnostics.AddError(
			"Missing Platform User Access Version",
			"The current state for optimi_platform_user_access does not contain a valid access_version for expectedVersion. Refresh state and retry.",
		)
		return
	}

	reason := resolveAuditReason(plan.AuditReason, r.data, path.Root("audit_reason"), &resp.Diagnostics)
	staffRoles := stringSetToSortedSlice(ctx, plan.StaffRoles, &resp.Diagnostics)
	staffTenantIDs := stringSetToSortedSlice(ctx, plan.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if staffRoles == nil {
		staffRoles = []string{}
	}
	if staffTenantIDs == nil {
		staffTenantIDs = []string{}
	}

	active := plan.Active.ValueBool()
	body := platformapi.PatchPlatformUserJSONRequestBody{
		ExpectedVersion: int(priorState.AccessVersion.ValueInt64()),
		Active:          &active,
		StaffRoles:      &staffRoles,
		StaffTenantIds:  &staffTenantIDs,
		Reason:          reason,
	}

	apiResp, err := r.data.Client.API().PatchPlatformUserWithResponse(ctx, plan.UserID.ValueString(), body)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi platform user access", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi platform user access", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"PATCH /v1/platform/users/{userId} returned a successful status without a JSON user object.",
		)
		return
	}

	nextState := mapPlatformUserToAccessResourceModel(ctx, *apiResp.JSON200, plan.AuditReason, plan.RevokeOnDestroy, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *PlatformUserAccessResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_platform_user_access. Please report this issue to the provider developers.",
		)
		return
	}

	var state platformUserAccessResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	revoke := true
	if !state.RevokeOnDestroy.IsNull() && !state.RevokeOnDestroy.IsUnknown() {
		revoke = state.RevokeOnDestroy.ValueBool()
	}

	if !revoke {
		resp.Diagnostics.AddWarning(
			"Platform User Access Removed From State Without Revocation",
			fmt.Sprintf(
				"Platform user access for %s was removed from OpenTofu/Terraform state without revoking staff roles or staff tenant assignments on Optimi Platform because revoke_on_destroy is false.",
				state.UserID.ValueString(),
			),
		)
		return
	}

	reason := resolveAuditReason(state.AuditReason, r.data, path.Root("audit_reason"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	userID := state.UserID.ValueString()
	var expectedVersion int
	if !state.AccessVersion.IsNull() && !state.AccessVersion.IsUnknown() && state.AccessVersion.ValueInt64() >= 1 {
		expectedVersion = int(state.AccessVersion.ValueInt64())
	} else {
		getResp, err := r.data.Client.API().GetPlatformUserWithResponse(ctx, userID)
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user before revoking access", err)
			return
		}
		if err := client.CheckResponse(getResp.HTTPResponse, getResp.Body); err != nil {
			if client.IsNotFound(err) {
				return
			}
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user before revoking access", err)
			return
		}
		if getResp.JSON200 == nil || getResp.JSON200.AccessVersion < 1 {
			resp.Diagnostics.AddError(
				"Unexpected Optimi API Response",
				"GET /v1/platform/users/{userId} returned a missing or invalid accessVersion while revoking access.",
			)
			return
		}
		expectedVersion = getResp.JSON200.AccessVersion
	}

	emptyRoles := []string{}
	emptyTenants := []string{}
	body := platformapi.PatchPlatformUserJSONRequestBody{
		ExpectedVersion: expectedVersion,
		// Active is intentionally omitted so account suspension status is left unchanged.
		StaffRoles:     &emptyRoles,
		StaffTenantIds: &emptyTenants,
		Reason:         reason,
	}

	apiResp, err := r.data.Client.API().PatchPlatformUserWithResponse(ctx, userID, body)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to revoke Optimi platform user access", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to revoke Optimi platform user access", err)
		return
	}
}

func (r *PlatformUserAccessResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	userID := strings.TrimSpace(req.ID)
	if userID == "" {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			"Expected a non-empty user UUID when importing optimi_platform_user_access.",
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), userID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("revoke_on_destroy"), true)...)
}

func mapPlatformUserToAccessResourceModel(
	ctx context.Context,
	user platformapi.PlatformUser,
	auditReason types.String,
	revokeOnDestroy types.Bool,
	diags *diag.Diagnostics,
) platformUserAccessResourceModel {
	if revokeOnDestroy.IsNull() || revokeOnDestroy.IsUnknown() {
		revokeOnDestroy = types.BoolValue(true)
	}
	return platformUserAccessResourceModel{
		UserID:          types.StringValue(user.Id),
		Active:          types.BoolValue(user.Active),
		StaffRoles:      sortedSliceToStringSet(ctx, user.StaffRoles, diags),
		StaffTenantIDs:  sortedSliceToStringSet(ctx, staffTenantIDsFromMemberships(user.Memberships), diags),
		AuditReason:     auditReason,
		RevokeOnDestroy: revokeOnDestroy,
		AccessVersion:   types.Int64Value(int64(user.AccessVersion)),
		Email:           types.StringValue(user.Email),
		DisplayName:     types.StringValue(user.DisplayName),
		ReachAll:        types.BoolValue(user.ReachAll),
	}
}
