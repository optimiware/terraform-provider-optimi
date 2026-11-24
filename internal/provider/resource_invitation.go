package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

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

const (
	invitationListPageLimit = 100
	maxInvitationListPages  = 1000
)

var (
	_ resource.Resource                = (*invitationResource)(nil)
	_ resource.ResourceWithConfigure   = (*invitationResource)(nil)
	_ resource.ResourceWithImportState = (*invitationResource)(nil)
)

// NewInvitationResource returns the optimi_invitation resource implementation.
func NewInvitationResource() resource.Resource {
	return &invitationResource{}
}

type invitationResource struct {
	data *ProviderData
}

type invitationResourceModel struct {
	ID         types.String `tfsdk:"id"`
	TenantID   types.String `tfsdk:"tenant_id"`
	Email      types.String `tfsdk:"email"`
	Roles      types.Set    `tfsdk:"roles"`
	Generation types.Int64  `tfsdk:"generation"`
	Status     types.String `tfsdk:"status"`
	MemberID   types.String `tfsdk:"member_id"`
	ExpiresAt  types.String `tfsdk:"expires_at"`
	CreatedAt  types.String `tfsdk:"created_at"`
	IssuedAt   types.String `tfsdk:"issued_at"`
	AcceptedAt types.String `tfsdk:"accepted_at"`
}

func (r *invitationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_invitation"
}

func (r *invitationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a tenant-scoped invitation (`POST /v1/invitations`, `PATCH /v1/invitations/{invitationId}`, `POST /v1/invitations/{invitationId}/revoke`). Requires `tenancy:members:manage` and sends `X-Optimi-Tenant`. Editing an open invitation updates `email` and/or `roles`, increments `generation`, and emails a replacement link. Revoked invitations are treated as removed on refresh; accepted invitations are preserved in state and destroying them is a no-op because membership is managed separately.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the invitation assigned by Optimi Platform.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Tenant UUID sent in `X-Optimi-Tenant`. Falls back to the provider-level `tenant_id` (`OPTIMI_TENANT_ID`) when omitted. Changing this forces a new invitation to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					invitationNotBlankValidator{},
				},
			},
			"email": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Recipient email address for the invitation. May be updated in-place while the invitation is pending or expired.",
				Validators: []validator.String{
					invitationNotBlankValidator{},
				},
			},
			"roles": schema.SetAttribute{
				ElementType:         types.StringType,
				Required:            true,
				MarkdownDescription: "Non-empty set of customer role names offered by this invitation. May be updated in-place while the invitation is pending or expired.",
				Validators: []validator.Set{
					setSizeAtLeastValidator{min: 1},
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
				MarkdownDescription: "Membership UUID created when the invitation was accepted, while that membership still exists.",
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

func (r *invitationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *invitationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var plan invitationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	roles := stringSetToSortedSlice(ctx, plan.Roles, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	body := platformapi.CreateInvitationJSONRequestBody{
		Email: openapi_types.Email(plan.Email.ValueString()),
		Roles: &roles,
	}

	apiResp, err := r.data.Client.API().CreateInvitationWithResponse(
		ctx,
		&platformapi.CreateInvitationParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create Optimi invitation", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create Optimi invitation", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"POST /v1/invitations returned a successful status without a JSON invitation object.",
		)
		return
	}

	state := mapInvitationToResourceModel(ctx, *apiResp.JSON201, tenantID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *invitationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var state invitationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	targetID := state.ID.ValueString()
	found, ok := r.findInvitation(ctx, tenantID, targetID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if !ok || found.Status == platformapi.InvitationStatusRevoked {
		resp.State.RemoveResource(ctx)
		return
	}

	nextState := mapInvitationToResourceModel(ctx, found, tenantID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *invitationResource) findInvitation(ctx context.Context, tenantID, targetID string, diags *diag.Diagnostics) (platformapi.Invitation, bool) {
	limit := platformapi.Limit(invitationListPageLimit)
	var cursor *platformapi.Cursor
	seenCursors := make(map[string]struct{})

	for pageCount := 0; pageCount < maxInvitationListPages; pageCount++ {
		apiResp, err := r.data.Client.API().ListInvitationsWithResponse(ctx, &platformapi.ListInvitationsParams{
			XOptimiTenant: tenantHeader(tenantID),
			Limit:         &limit,
			Cursor:        cursor,
		})
		if err != nil {
			addAPIErrorDiagnostic(diags, "Unable to read Optimi invitation", err)
			return platformapi.Invitation{}, false
		}
		if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
			addAPIErrorDiagnostic(diags, "Unable to read Optimi invitation", err)
			return platformapi.Invitation{}, false
		}
		if apiResp.JSON200 == nil {
			diags.AddError(
				"Unexpected Optimi API Response",
				"GET /v1/invitations returned a successful status without a JSON invitation page.",
			)
			return platformapi.Invitation{}, false
		}

		for _, item := range apiResp.JSON200.Items {
			if item.Id == targetID {
				return item, true
			}
		}

		if apiResp.JSON200.NextCursor == nil {
			return platformapi.Invitation{}, false
		}
		next := strings.TrimSpace(*apiResp.JSON200.NextCursor)
		if next == "" {
			return platformapi.Invitation{}, false
		}
		if _, dup := seenCursors[next]; dup {
			diags.AddError(
				"Unexpected Optimi API Pagination Loop",
				fmt.Sprintf("GET /v1/invitations repeated pagination cursor %q while reading invitation %q.", next, targetID),
			)
			return platformapi.Invitation{}, false
		}
		seenCursors[next] = struct{}{}
		cursor = &next
	}

	diags.AddError(
		"Exceeded Optimi Invitation Pagination Limit",
		fmt.Sprintf("GET /v1/invitations exceeded %d pages without locating invitation %q.", maxInvitationListPages, targetID),
	)
	return platformapi.Invitation{}, false
}

func (r *invitationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var plan invitationResourceModel
	var priorState invitationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &priorState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(priorState.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	if priorState.Generation.IsNull() || priorState.Generation.IsUnknown() || priorState.Generation.ValueInt64() < 1 {
		resp.Diagnostics.AddError(
			"Missing Invitation Generation",
			"The current state for optimi_invitation does not contain a valid generation for expectedGeneration. Refresh state and retry.",
		)
		return
	}

	body := platformapi.EditInvitationJSONRequestBody{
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

	if !hasAPIChange {
		resp.Diagnostics.Append(resp.State.Set(ctx, &priorState)...)
		return
	}

	apiResp, err := r.data.Client.API().EditInvitationWithResponse(
		ctx,
		priorState.ID.ValueString(),
		&platformapi.EditInvitationParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
		body,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi invitation", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi invitation", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"PATCH /v1/invitations/{invitationId} returned a successful status without a JSON invitation object.",
		)
		return
	}

	nextState := mapInvitationToResourceModel(ctx, *apiResp.JSON200, tenantID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *invitationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before revoking optimi_invitation. Please report this issue to the provider developers.",
		)
		return
	}

	var state invitationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().RevokeInvitationWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.RevokeInvitationParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to revoke Optimi invitation", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if isIgnorableInvitationRevokeError(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to revoke Optimi invitation", err)
		return
	}
}

func (r *invitationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := parseCompositeID(req.ID, 2)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected composite import ID in the form <tenant_id>/<invitation_id>: %s", err.Error()),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

func mapInvitationToResourceModel(ctx context.Context, inv platformapi.Invitation, fallbackTenantID string, diags *diag.Diagnostics) invitationResourceModel {
	tenantID := strings.TrimSpace(inv.TenantId)
	if tenantID == "" {
		tenantID = fallbackTenantID
	}

	return invitationResourceModel{
		ID:         types.StringValue(inv.Id),
		TenantID:   types.StringValue(tenantID),
		Email:      types.StringValue(string(inv.Email)),
		Roles:      sortedSliceToStringSet(ctx, inv.Roles, diags),
		Generation: types.Int64Value(int64(inv.Generation)),
		Status:     types.StringValue(string(inv.Status)),
		MemberID:   invitationOptionalStringValue(inv.MemberId),
		ExpiresAt:  invitationTimeRFC3339Value(inv.ExpiresAt),
		CreatedAt:  invitationTimeRFC3339Value(inv.CreatedAt),
		IssuedAt:   invitationTimeRFC3339Value(inv.IssuedAt),
		AcceptedAt: invitationOptionalTimeRFC3339Value(inv.AcceptedAt),
	}
}

// isIgnorableInvitationRevokeError reports whether an error returned by a
// revoke endpoint indicates the invitation is already absent or in a terminal
// state (404 Not Found, 410 Gone, or 409 invitation_closed for an already
// accepted invitation).
func isIgnorableInvitationRevokeError(err error) bool {
	if client.IsNotFound(err) {
		return true
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		return false
	}
	if apiErr.StatusCode == http.StatusGone {
		return true
	}
	return apiErr.StatusCode == http.StatusConflict && apiErr.Code == "invitation_closed"
}

func invitationOptionalStringValue(v *string) types.String {
	if v == nil || *v == "" {
		return types.StringNull()
	}
	return types.StringValue(*v)
}

func invitationTimeRFC3339Value(t time.Time) types.String {
	if t.IsZero() {
		return types.StringNull()
	}
	return types.StringValue(t.UTC().Format(time.RFC3339))
}

func invitationOptionalTimeRFC3339Value(t *time.Time) types.String {
	if t == nil || t.IsZero() {
		return types.StringNull()
	}
	return types.StringValue(t.UTC().Format(time.RFC3339))
}

type invitationNotBlankValidator struct{}

func (v invitationNotBlankValidator) Description(_ context.Context) string {
	return "value must not be empty or whitespace-only"
}

func (v invitationNotBlankValidator) MarkdownDescription(_ context.Context) string {
	return "value must not be empty or whitespace-only"
}

func (v invitationNotBlankValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if strings.TrimSpace(req.ConfigValue.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Attribute Value",
			fmt.Sprintf("Attribute %s must not be empty or whitespace-only.", req.Path),
		)
	}
}
