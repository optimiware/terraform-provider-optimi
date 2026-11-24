package provider

import (
	"context"
	"fmt"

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
	_ resource.Resource                = (*TenantSubscriptionResource)(nil)
	_ resource.ResourceWithConfigure   = (*TenantSubscriptionResource)(nil)
	_ resource.ResourceWithImportState = (*TenantSubscriptionResource)(nil)
)

// TenantSubscriptionResource manages a tenant's Optimi Platform subscription.
type TenantSubscriptionResource struct {
	data *ProviderData
}

type tenantSubscriptionResourceModel struct {
	ID              types.String `tfsdk:"id"`
	TenantID        types.String `tfsdk:"tenant_id"`
	Plan            types.String `tfsdk:"plan"`
	Status          types.String `tfsdk:"status"`
	CancelOnDestroy types.Bool   `tfsdk:"cancel_on_destroy"`
	CreatedAt       types.String `tfsdk:"created_at"`
}

// NewTenantSubscriptionResource constructs a new optimi_tenant_subscription resource.
func NewTenantSubscriptionResource() resource.Resource {
	return &TenantSubscriptionResource{}
}

func (r *TenantSubscriptionResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenant_subscription"
}

func (r *TenantSubscriptionResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a subscription for an Optimi Platform tenant (`GET /v1/subscriptions`, `POST /v1/subscriptions`, `PATCH /v1/subscriptions/{subscriptionId}`). This is a tenant-scoped resource that sends `X-Optimi-Tenant` and requires `billing:customer:read` / `billing:customer:manage`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the subscription assigned by Optimi Platform.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "UUID of the tenant sent in `X-Optimi-Tenant`. Falls back to the provider's `tenant_id` (`OPTIMI_TENANT_ID`) and persists the resolved value in state. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"plan": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Edition plan slug for the subscription (for example `free`, `essential`, `business`, or `enterprise`). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"status": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Subscription lifecycle status: `active`, `paused`, `cancelled`, or `expired`. Newly created subscriptions start as `active`; setting a different status applies a follow-up update after creation.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					tenantStringOneOf(
						string(platformapi.SubscriptionStatusActive),
						string(platformapi.SubscriptionStatusPaused),
						string(platformapi.SubscriptionStatusCancelled),
						string(platformapi.SubscriptionStatusExpired),
					),
				},
			},
			"cancel_on_destroy": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Client-only lifecycle setting controlling destroy behavior. When `true` (default), destroying this resource calls `PATCH /v1/subscriptions/{subscriptionId}` with `status = \"cancelled\"`. When `false`, the subscription is removed from state without calling the Optimi Platform API.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the subscription was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (r *TenantSubscriptionResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *TenantSubscriptionResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan tenantSubscriptionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	createResp, err := r.data.Client.API().CreateSubscriptionWithResponse(
		ctx,
		&platformapi.CreateSubscriptionParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.CreateSubscriptionRequest{
			Plan: plan.Plan.ValueString(),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create tenant subscription", err)
		return
	}
	if err := client.CheckResponse(createResp.HTTPResponse, createResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create tenant subscription", err)
		return
	}
	if createResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty payload after creating the subscription.",
		)
		return
	}

	sub := *createResp.JSON201

	if !plan.Status.IsNull() && !plan.Status.IsUnknown() && plan.Status.ValueString() != string(sub.Status) {
		desiredStatus := platformapi.PatchSubscriptionRequestStatus(plan.Status.ValueString())
		patchResp, patchErr := r.data.Client.API().PatchSubscriptionWithResponse(
			ctx,
			sub.Id,
			&platformapi.PatchSubscriptionParams{
				XOptimiTenant:  tenantHeader(tenantID),
				IdempotencyKey: newIdempotencyKey(),
			},
			platformapi.PatchSubscriptionRequest{
				Status: &desiredStatus,
			},
		)
		if patchErr == nil {
			patchErr = client.CheckResponse(patchResp.HTTPResponse, patchResp.Body)
		}
		if patchErr != nil {
			// Persist the newly created subscription in state so it is not orphaned.
			partialState := tenantSubscriptionResourceModel{
				TenantID:        types.StringValue(tenantID),
				CancelOnDestroy: plan.CancelOnDestroy,
			}
			populateTenantSubscriptionState(&partialState, sub)
			resp.Diagnostics.Append(resp.State.Set(ctx, &partialState)...)
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to apply initial subscription status after creation", patchErr)
			return
		}
		if patchResp.JSON200 == nil {
			partialState := tenantSubscriptionResourceModel{
				TenantID:        types.StringValue(tenantID),
				CancelOnDestroy: plan.CancelOnDestroy,
			}
			populateTenantSubscriptionState(&partialState, sub)
			resp.Diagnostics.Append(resp.State.Set(ctx, &partialState)...)
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				"The Optimi Platform API returned an empty payload after updating the initial subscription status.",
			)
			return
		}
		sub = *patchResp.JSON200
	}

	state := tenantSubscriptionResourceModel{
		TenantID:        types.StringValue(tenantID),
		CancelOnDestroy: plan.CancelOnDestroy,
	}
	populateTenantSubscriptionState(&state, sub)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *TenantSubscriptionResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state tenantSubscriptionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().ListSubscriptionsWithResponse(
		ctx,
		&platformapi.ListSubscriptionsParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant subscription", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant subscription", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty subscription list payload.",
		)
		return
	}

	var found *platformapi.Subscription
	targetID := state.ID.ValueString()
	for i := range *apiResp.JSON200 {
		if (*apiResp.JSON200)[i].Id == targetID {
			found = &(*apiResp.JSON200)[i]
			break
		}
	}
	if found == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	state.TenantID = types.StringValue(tenantID)
	populateTenantSubscriptionState(&state, *found)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *TenantSubscriptionResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan tenantSubscriptionResourceModel
	var state tenantSubscriptionResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	statusChanged := !plan.Status.IsNull() && !plan.Status.IsUnknown() && !plan.Status.Equal(state.Status)
	if !statusChanged {
		// Only client-side lifecycle settings (cancel_on_destroy) changed.
		newState := state
		newState.TenantID = types.StringValue(tenantID)
		newState.CancelOnDestroy = plan.CancelOnDestroy
		resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
		return
	}

	desiredStatus := platformapi.PatchSubscriptionRequestStatus(plan.Status.ValueString())
	apiResp, err := r.data.Client.API().PatchSubscriptionWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchSubscriptionParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PatchSubscriptionRequest{
			Status: &desiredStatus,
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant subscription", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant subscription", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty payload after updating the subscription.",
		)
		return
	}

	newState := tenantSubscriptionResourceModel{
		TenantID:        types.StringValue(tenantID),
		CancelOnDestroy: plan.CancelOnDestroy,
	}
	populateTenantSubscriptionState(&newState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

func (r *TenantSubscriptionResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state tenantSubscriptionResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	cancel := true
	if !state.CancelOnDestroy.IsNull() && !state.CancelOnDestroy.IsUnknown() {
		cancel = state.CancelOnDestroy.ValueBool()
	}

	if !cancel {
		resp.Diagnostics.AddWarning(
			"Subscription Removed From State Without Cancellation",
			fmt.Sprintf(
				"Subscription %q (plan %q, tenant %s) was removed from OpenTofu/Terraform state without cancelling it on Optimi Platform because cancel_on_destroy is false.",
				state.ID.ValueString(),
				state.Plan.ValueString(),
				state.TenantID.ValueString(),
			),
		)
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	cancelled := platformapi.PatchSubscriptionRequestStatusCancelled
	apiResp, err := r.data.Client.API().PatchSubscriptionWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchSubscriptionParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PatchSubscriptionRequest{
			Status: &cancelled,
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to cancel tenant subscription", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to cancel tenant subscription", err)
		return
	}
}

func (r *TenantSubscriptionResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := parseCompositeID(req.ID, 2)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected import ID in the format <tenant_id>/<subscription_id>: %v", err),
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("cancel_on_destroy"), true)...)
}

func populateTenantSubscriptionState(state *tenantSubscriptionResourceModel, sub platformapi.Subscription) {
	state.ID = types.StringValue(sub.Id)
	state.Plan = types.StringValue(sub.Plan)
	state.Status = types.StringValue(string(sub.Status))
	state.CreatedAt = tenantTimeRFC3339Value(sub.CreatedAt)
}
