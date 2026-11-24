package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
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
	_ resource.Resource                = (*MemberFeatureResource)(nil)
	_ resource.ResourceWithConfigure   = (*MemberFeatureResource)(nil)
	_ resource.ResourceWithImportState = (*MemberFeatureResource)(nil)
)

// MemberFeatureResource manages a per-member feature access override in a tenant.
type MemberFeatureResource struct {
	data *ProviderData
}

type memberFeatureResourceModel struct {
	ID          types.String `tfsdk:"id"`
	TenantID    types.String `tfsdk:"tenant_id"`
	MemberID    types.String `tfsdk:"member_id"`
	Feature     types.String `tfsdk:"feature"`
	Access      types.String `tfsdk:"access"`
	Effective   types.Bool   `tfsdk:"effective"`
	Reason      types.String `tfsdk:"reason"`
	InPlan      types.Bool   `tfsdk:"in_plan"`
	RoleDefault types.Bool   `tfsdk:"role_default"`
}

// NewMemberFeatureResource constructs a new optimi_member_feature resource.
func NewMemberFeatureResource() resource.Resource {
	return &MemberFeatureResource{}
}

func (r *MemberFeatureResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member_feature"
}

func (r *MemberFeatureResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a per-member feature access override in an Optimi Platform tenant (`GET /v1/members/{memberId}/features`, `PUT /v1/members/{memberId}/features/{feature}`). Destroying this resource resets the override to `inherit`. Tenant-scoped resource that requires `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Composite identifier in the form `<tenant_id>/<member_id>/<feature>`.",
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
				MarkdownDescription: "UUID of the tenant member whose feature access is overridden. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
			"feature": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Catalog feature key (for example `spider` or `purge`; see `data.optimi_features`). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
			"access": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Override mode for the feature: `allow`, `deny`, or `inherit` (follow the member's roles).",
				Validators: []validator.String{
					tenantStringOneOf(
						string(platformapi.FeatureAccessAllow),
						string(platformapi.FeatureAccessDeny),
						string(platformapi.FeatureAccessInherit),
					),
				},
			},
			"effective": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the member can currently use the feature after applying platform switches, tenant plan, roles, and overrides.",
			},
			"reason": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Explanation code for the member's effective feature access (for example `allowed_for_member`, `denied_for_member`, `granted_by_role`, `not_in_plan`, `not_in_role`, or `disabled_on_platform`).",
			},
			"in_plan": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the tenant's current plan includes this feature.",
			},
			"role_default": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the member's assigned roles alone grant this feature without an override.",
			},
		},
	}
}

func (r *MemberFeatureResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *MemberFeatureResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_member_feature. Please report this issue to the provider developers.",
		)
		return
	}

	var plan memberFeatureResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(plan.MemberID.ValueString())
	featureKey := strings.TrimSpace(plan.Feature.ValueString())

	mf, ok := r.putMemberFeature(ctx, tenantID, memberID, featureKey, platformapi.FeatureAccess(plan.Access.ValueString()), "Unable to set member feature access", &resp.Diagnostics)
	if !ok {
		return
	}

	state := mapMemberFeatureToResourceModel(tenantID, memberID, mf)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *MemberFeatureResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_member_feature. Please report this issue to the provider developers.",
		)
		return
	}

	var state memberFeatureResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(state.MemberID.ValueString())
	featureKey := strings.TrimSpace(state.Feature.ValueString())

	apiResp, err := r.data.Client.API().GetMemberFeaturesWithResponse(
		ctx,
		memberID,
		&platformapi.GetMemberFeaturesParams{
			XOptimiTenant: tenantHeader(tenantID),
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read member feature access", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read member feature access", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"GET /v1/members/{memberId}/features returned a successful status without a JSON payload.",
		)
		return
	}

	mf, found := findMemberFeature(apiResp.JSON200.Features, featureKey)
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}

	nextState := mapMemberFeatureToResourceModel(tenantID, memberID, mf)
	resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
}

func (r *MemberFeatureResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_member_feature. Please report this issue to the provider developers.",
		)
		return
	}

	var plan memberFeatureResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(plan.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(plan.MemberID.ValueString())
	featureKey := strings.TrimSpace(plan.Feature.ValueString())

	mf, ok := r.putMemberFeature(ctx, tenantID, memberID, featureKey, platformapi.FeatureAccess(plan.Access.ValueString()), "Unable to update member feature access", &resp.Diagnostics)
	if !ok {
		return
	}

	state := mapMemberFeatureToResourceModel(tenantID, memberID, mf)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *MemberFeatureResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_member_feature. Please report this issue to the provider developers.",
		)
		return
	}

	var state memberFeatureResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, r.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	memberID := strings.TrimSpace(state.MemberID.ValueString())
	featureKey := strings.TrimSpace(state.Feature.ValueString())

	apiResp, err := r.data.Client.API().PutMemberFeatureWithResponse(
		ctx,
		memberID,
		featureKey,
		&platformapi.PutMemberFeatureParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PutMemberFeatureJSONRequestBody{
			Access: platformapi.FeatureAccessInherit,
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to reset member feature access", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to reset member feature access", err)
		return
	}
}

func (r *MemberFeatureResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts, err := parseCompositeID(req.ID, 3)
	if err != nil {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			fmt.Sprintf("Expected composite import ID <tenant_id>/<member_id>/<feature> for optimi_member_feature: %v", err),
		)
		return
	}

	tenantID, memberID, featureKey := parts[0], parts[1], parts[2]
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), formatCompositeID(tenantID, memberID, featureKey))...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("tenant_id"), tenantID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("member_id"), memberID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("feature"), featureKey)...)
}

func (r *MemberFeatureResource) putMemberFeature(
	ctx context.Context,
	tenantID string,
	memberID string,
	featureKey string,
	access platformapi.FeatureAccess,
	errSummary string,
	diags *diag.Diagnostics,
) (platformapi.MemberFeature, bool) {
	apiResp, err := r.data.Client.API().PutMemberFeatureWithResponse(
		ctx,
		memberID,
		featureKey,
		&platformapi.PutMemberFeatureParams{
			XOptimiTenant:  tenantHeader(tenantID),
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PutMemberFeatureJSONRequestBody{
			Access: access,
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(diags, errSummary, err)
		return platformapi.MemberFeature{}, false
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(diags, errSummary, err)
		return platformapi.MemberFeature{}, false
	}
	if apiResp.JSON200 == nil {
		diags.AddError(
			"Unexpected API Response",
			"PUT /v1/members/{memberId}/features/{feature} returned a successful status without a JSON payload.",
		)
		return platformapi.MemberFeature{}, false
	}

	mf, found := findMemberFeature(apiResp.JSON200.Features, featureKey)
	if !found {
		diags.AddError(
			"Unexpected API Response",
			fmt.Sprintf("PUT /v1/members/{memberId}/features/%s did not include feature %q in its response.", featureKey, featureKey),
		)
		return platformapi.MemberFeature{}, false
	}

	return mf, true
}

func findMemberFeature(items []platformapi.MemberFeature, key string) (platformapi.MemberFeature, bool) {
	for _, item := range items {
		if item.Key == key {
			return item, true
		}
	}
	return platformapi.MemberFeature{}, false
}

func mapMemberFeatureToResourceModel(tenantID, memberID string, mf platformapi.MemberFeature) memberFeatureResourceModel {
	return memberFeatureResourceModel{
		ID:          types.StringValue(formatCompositeID(tenantID, memberID, mf.Key)),
		TenantID:    types.StringValue(tenantID),
		MemberID:    types.StringValue(memberID),
		Feature:     types.StringValue(mf.Key),
		Access:      types.StringValue(string(mf.Access)),
		Effective:   types.BoolValue(mf.Effective),
		Reason:      types.StringValue(string(mf.Reason)),
		InPlan:      types.BoolValue(mf.InPlan),
		RoleDefault: types.BoolValue(mf.RoleDefault),
	}
}
