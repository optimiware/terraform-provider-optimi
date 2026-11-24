package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ resource.Resource                = (*platformInvitationResource)(nil)
	_ resource.ResourceWithConfigure   = (*platformInvitationResource)(nil)
	_ resource.ResourceWithImportState = (*platformInvitationResource)(nil)
)

// NewPlatformInvitationResource returns the optimi_platform_invitation resource implementation.
func NewPlatformInvitationResource() resource.Resource {
	return &platformInvitationResource{}
}

type platformInvitationResource struct {
	data *ProviderData
}

type platformInvitationResourceModel struct {
	ID             types.String `tfsdk:"id"`
	TenantID       types.String `tfsdk:"tenant_id"`
	Email          types.String `tfsdk:"email"`
	Roles          types.Set    `tfsdk:"roles"`
	StaffTenantIDs types.Set    `tfsdk:"staff_tenant_ids"`
	Kind           types.String `tfsdk:"kind"`
	Generation     types.Int64  `tfsdk:"generation"`
	Status         types.String `tfsdk:"status"`
	MemberID       types.String `tfsdk:"member_id"`
	UserID         types.String `tfsdk:"user_id"`
	ExpiresAt      types.String `tfsdk:"expires_at"`
	CreatedAt      types.String `tfsdk:"created_at"`
	IssuedAt       types.String `tfsdk:"issued_at"`
	AcceptedAt     types.String `tfsdk:"accepted_at"`
}

func (r *platformInvitationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_platform_invitation"
}

func (r *platformInvitationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an installation-wide customer or staff invitation via the platform directory (`POST /v1/platform/invitations`, `PATCH /v1/platform/invitations/{invitationId}`, `POST /v1/platform/invitations/{invitationId}/revoke`). Requires `platform:admin:access` with platform-wide reach and omits `X-Optimi-Tenant` on every request. The target organization's stored kind determines whether the invitation is `tenant` (customer organization) or `staff` (operator organization). Revoked invitations are treated as removed on refresh; accepted invitations are preserved in state and destroying them is a no-op because access is managed separately.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the invitation assigned by Optimi Platform.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"tenant_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Target organization UUID sent in the request body (`tenantId`), either a customer organization (`kind = \"tenant\"`) or an operator organization (`kind = \"staff\"`). Never sent in `X-Optimi-Tenant`. Changing this forces a new invitation to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					invitationNotBlankValidator{},
				},
			},
			"email": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Recipient email address for the invitation. For operator organizations (`kind = \"staff\"`), this address must be on the configured staff domain. May be updated in-place while the invitation is pending or expired.",
				Validators: []validator.String{
					invitationNotBlankValidator{},
				},
			},
			"roles": schema.SetAttribute{
				ElementType:         types.StringType,
				Required:            true,
				MarkdownDescription: "Non-empty set of customer roles (for customer organizations) or staff roles (for operator organizations) offered by this invitation. May be updated in-place while the invitation is pending or expired.",
				Validators: []validator.Set{
					setSizeAtLeastValidator{min: 1},
				},
			},
			"staff_tenant_ids": schema.SetAttribute{
				ElementType:         types.StringType,
				Optional:            true,
				MarkdownDescription: "Optional set of active customer tenant UUIDs proposed for role-less Staff access on staff invitations. Only valid when targeting an operator organization (`kind = \"staff\"`). May be updated in-place while the invitation is pending or expired.",
			},
			"kind": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Invitation kind derived from the target organization: `tenant` (customer organization) or `staff` (operator organization).",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"generation": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Optimistic concurrency generation maintained by Optimi Platform. Increments on every edit or resend and is sent as `expectedGeneration`.",
			},
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Derived lifecycle status of the invitation: `pending`, `accepted`, `expired`, or `revoked`.",
			},
			"member_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Membership UUID created in the target organization when the invitation was accepted, while that membership still exists.",
			},
			"user_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Platform user UUID of the accepting person, while that account exists.",
			},
			"expires_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the current invitation link expires.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the invitation was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"issued_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the current invitation link was issued.",
			},
			"accepted_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the invitation was accepted, if applicable.",
			},
		},
	}
}

func (r *platformInvitationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *platformInvitationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_platform_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var plan platformInvitationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	roles := stringSetToSortedSlice(ctx, plan.Roles, &resp.Diagnostics)
	staffTenantIDs := stringSetToSortedSlice(ctx, plan.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	body := platformapi.CreatePlatformInvitationJSONRequestBody{
		TenantId: plan.TenantID.ValueString(),
		Email:    openapi_types.Email(plan.Email.ValueString()),
		Roles:    &roles,
	}
	if len(staffTenantIDs) > 0 {
		body.StaffTenantIds = &staffTenantIDs
	}

	apiResp, err := r.data.Client.API().CreatePlatformInvitationWithResponse(
		ctx,
		&platformapi.CreatePlatformInvitationParams{
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create Optimi platform invitation", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create Optimi platform invitation", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"POST /v1/platform/invitations returned a successful status without a JSON platform invitation object.",
		)
		return
	}

	state := mapPlatformInvitationToResourceModel(ctx, *apiResp.JSON201, plan.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *platformInvitationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_platform_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var state platformInvitationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	targetID := state.ID.ValueString()
	found, ok := r.findPlatformInvitation(ctx, targetID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !ok || found.Status == platformapi.InvitationStatusRevoked {
		resp.State.RemoveResource(ctx)
		return
	}

	nextState := mapPlatformInvitationToResourceModel(ctx, found, state.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *platformInvitationResource) findPlatformInvitation(ctx context.Context, targetID string, diags *diag.Diagnostics) (platformapi.PlatformInvitation, bool) {
	limit := platformapi.Limit(invitationListPageLimit)
	var cursor *platformapi.Cursor
	seenCursors := make(map[string]struct{})

	for pageCount := 0; pageCount < maxInvitationListPages; pageCount++ {
		apiResp, err := r.data.Client.API().ListPlatformInvitationsWithResponse(ctx, &platformapi.ListPlatformInvitationsParams{
			Limit:  &limit,
			Cursor: cursor,
		})
		if err != nil {
			addAPIErrorDiagnostic(diags, "Unable to read Optimi platform invitation", err)
			return platformapi.PlatformInvitation{}, false
		}
		if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
			addAPIErrorDiagnostic(diags, "Unable to read Optimi platform invitation", err)
			return platformapi.PlatformInvitation{}, false
		}
		if apiResp.JSON200 == nil {
			diags.AddError(
				"Unexpected Optimi API Response",
				"GET /v1/platform/invitations returned a successful status without a JSON platform invitation page.",
			)
			return platformapi.PlatformInvitation{}, false
		}

		for _, item := range apiResp.JSON200.Items {
			if item.Id == targetID {
				return item, true
			}
		}

		if apiResp.JSON200.NextCursor == nil {
			return platformapi.PlatformInvitation{}, false
		}
		next := strings.TrimSpace(*apiResp.JSON200.NextCursor)
		if next == "" {
			return platformapi.PlatformInvitation{}, false
		}
		if _, dup := seenCursors[next]; dup {
			diags.AddError(
				"Unexpected Optimi API Pagination Loop",
				fmt.Sprintf("GET /v1/platform/invitations repeated pagination cursor %q while reading invitation %q.", next, targetID),
			)
			return platformapi.PlatformInvitation{}, false
		}
		seenCursors[next] = struct{}{}
		cursor = &next
	}

	diags.AddError(
		"Exceeded Optimi Platform Invitation Pagination Limit",
		fmt.Sprintf("GET /v1/platform/invitations exceeded %d pages without locating invitation %q.", maxInvitationListPages, targetID),
	)
	return platformapi.PlatformInvitation{}, false
}

func (r *platformInvitationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_platform_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var plan platformInvitationResourceModel
	var priorState platformInvitationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &priorState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if priorState.Generation.IsNull() || priorState.Generation.IsUnknown() || priorState.Generation.ValueInt64() < 1 {
		resp.Diagnostics.AddError(
			"Missing Invitation Generation",
			"The current state for optimi_platform_invitation does not contain a valid generation for expectedGeneration. Refresh state and retry.",
		)
		return
	}

	body := platformapi.EditPlatformInvitationJSONRequestBody{
		ExpectedGeneration: int(priorState.Generation.ValueInt64()),
	}
	hasAPIChange := false

	if !plan.Email.Equal(priorState.Email) {
		email := openapi_types.Email(plan.Email.ValueString())
		body.Email = &email
		hasAPIChange = true
	}
	if !plan.Roles.Equal(priorState.Roles) {
		roles := stringSetToSortedSlice(ctx, plan.Roles, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
		body.Roles = &roles
		hasAPIChange = true
	}

	priorStaffTenants := stringSetToSortedSlice(ctx, priorState.StaffTenantIDs, &resp.Diagnostics)
	planStaffTenants := stringSetToSortedSlice(ctx, plan.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !slices.Equal(priorStaffTenants, planStaffTenants) {
		if planStaffTenants == nil {
			planStaffTenants = []string{}
		}
		body.StaffTenantIds = &planStaffTenants
		hasAPIChange = true
	}

	if !hasAPIChange {
		// Only null vs empty-set representation of staff_tenant_ids changed.
		nextState := priorState
		nextState.StaffTenantIDs = plan.StaffTenantIDs
		resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
		return
	}

	apiResp, err := r.data.Client.API().EditPlatformInvitationWithResponse(
		ctx,
		priorState.ID.ValueString(),
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi platform invitation", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi platform invitation", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"PATCH /v1/platform/invitations/{invitationId} returned a successful status without a JSON platform invitation object.",
		)
		return
	}

	nextState := mapPlatformInvitationToResourceModel(ctx, *apiResp.JSON200, plan.StaffTenantIDs, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *platformInvitationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before revoking optimi_platform_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var state platformInvitationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().RevokePlatformInvitationWithResponse(ctx, state.ID.ValueString())
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to revoke Optimi platform invitation", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if isIgnorableInvitationRevokeError(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to revoke Optimi platform invitation", err)
		return
	}
}

func (r *platformInvitationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func mapPlatformInvitationToResourceModel(ctx context.Context, inv platformapi.PlatformInvitation, preferredStaffTenants types.Set, diags *diag.Diagnostics) platformInvitationResourceModel {
	return platformInvitationResourceModel{
		ID:             types.StringValue(inv.Id),
		TenantID:       types.StringValue(inv.TenantId),
		Email:          types.StringValue(string(inv.Email)),
		Roles:          sortedSliceToStringSet(ctx, inv.Roles, diags),
		StaffTenantIDs: mapOptionalStringSet(ctx, inv.StaffTenantIds, preferredStaffTenants, diags),
		Kind:           types.StringValue(string(inv.Kind)),
		Generation:     types.Int64Value(int64(inv.Generation)),
		Status:         types.StringValue(string(inv.Status)),
		MemberID:       invitationOptionalStringValue(inv.MemberId),
		UserID:         invitationOptionalStringValue(inv.UserId),
		ExpiresAt:      invitationTimeRFC3339Value(inv.ExpiresAt),
		CreatedAt:      invitationTimeRFC3339Value(inv.CreatedAt),
		IssuedAt:       invitationTimeRFC3339Value(inv.IssuedAt),
		AcceptedAt:     invitationOptionalTimeRFC3339Value(inv.AcceptedAt),
	}
}

// mapOptionalStringSet maps an API slice to an optional Terraform set while
// preserving null vs explicit empty-set representation when the API returns no
// elements.
func mapOptionalStringSet(ctx context.Context, values []string, preferred types.Set, diags *diag.Diagnostics) types.Set {
	if len(values) == 0 {
		if !preferred.IsNull() && !preferred.IsUnknown() {
			return sortedSliceToStringSet(ctx, nil, diags)
		}
		return types.SetNull(types.StringType)
	}
	return sortedSliceToStringSet(ctx, values, diags)
}
