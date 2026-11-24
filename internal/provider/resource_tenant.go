package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

const (
	tenantArchiveRetentionMinDays = 7
	tenantArchiveRetentionMaxDays = 30
)

var tenantSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

var (
	_ resource.Resource                = (*TenantResource)(nil)
	_ resource.ResourceWithConfigure   = (*TenantResource)(nil)
	_ resource.ResourceWithImportState = (*TenantResource)(nil)
)

// TenantResource manages an Optimi Platform tenant (organization).
type TenantResource struct {
	data *ProviderData
}

type tenantResourceModel struct {
	ID                   types.String `tfsdk:"id"`
	Slug                 types.String `tfsdk:"slug"`
	DisplayName          types.String `tfsdk:"display_name"`
	Kind                 types.String `tfsdk:"kind"`
	Plan                 types.String `tfsdk:"plan"`
	AuthOrgID            types.String `tfsdk:"auth_org_id"`
	Active               types.Bool   `tfsdk:"active"`
	ArchiveRetentionDays types.Int64  `tfsdk:"archive_retention_days"`
	DeactivateOnDestroy  types.Bool   `tfsdk:"deactivate_on_destroy"`
	CreatedAt            types.String `tfsdk:"created_at"`
	UpdatedAt            types.String `tfsdk:"updated_at"`
}

// NewTenantResource constructs a new optimi_tenant resource.
func NewTenantResource() resource.Resource {
	return &TenantResource{}
}

func (r *TenantResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenant"
}

func (r *TenantResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages an Optimi Platform tenant (organization). Creating a tenant requires `platform:admin:access` with platform-wide reach. Because Optimi Platform does not expose a tenant deletion endpoint, destroying this resource deactivates the tenant (`active = false`) by default unless `deactivate_on_destroy = false` is configured.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the tenant assigned by Optimi Platform.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"slug": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Immutable internal Optimi tenant identifier in kebab-case (`^[a-z0-9][a-z0-9-]{0,62}$`). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringRegex(tenantSlugPattern, "must start with a lowercase letter or digit and contain 1 to 63 lowercase letters, digits, or hyphens"),
				},
			},
			"display_name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Human-readable display name of the tenant.",
				Validators: []validator.String{
					tenantStringNotBlank(),
				},
			},
			"kind": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(string(platformapi.CreateTenantRequestKindCustomer)),
				MarkdownDescription: "Immutable organization kind: `customer` (default) or `operator`. Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringOneOf(
						string(platformapi.CreateTenantRequestKindCustomer),
						string(platformapi.CreateTenantRequestKindOperator),
					),
				},
			},
			"plan": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional initial subscription plan (`free`, `essential`, `business`, or `enterprise`) provisioned atomically when the tenant is created. This value is not returned by `GET /v1/tenants/{tenantId}` and is preserved in state; changing it forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					tenantStringOneOf(
						string(platformapi.CreateTenantRequestPlanFree),
						string(platformapi.CreateTenantRequestPlanEssential),
						string(platformapi.CreateTenantRequestPlanBusiness),
						string(platformapi.CreateTenantRequestPlanEnterprise),
					),
				},
			},
			"auth_org_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Optional immutable Auth0 organization identifier linked to this tenant (for example an operator organization or SSO organization). Changing this forces a new resource to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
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
				MarkdownDescription: "Whether the tenant is active. Defaults to `true`.",
			},
			"archive_retention_days": schema.Int64Attribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Number of days the archive retains raw request fields for this tenant (between `7` and `30`; defaults to `7` on Optimi Platform).",
				PlanModifiers: []planmodifier.Int64{
					int64planmodifier.UseStateForUnknown(),
				},
				Validators: []validator.Int64{
					tenantInt64Between(tenantArchiveRetentionMinDays, tenantArchiveRetentionMaxDays),
				},
			},
			"deactivate_on_destroy": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(true),
				MarkdownDescription: "Client-only lifecycle setting controlling destroy behavior. When `true` (default), destroying this resource calls `PATCH /v1/tenants/{tenantId}` with `active = false`. When `false`, the tenant is removed from state without calling the Optimi Platform API.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the tenant was created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the tenant was last updated.",
			},
		},
	}
}

func (r *TenantResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *TenantResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan tenantResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	createBody := platformapi.CreateTenantRequest{
		Slug:        plan.Slug.ValueString(),
		DisplayName: plan.DisplayName.ValueString(),
	}
	if !plan.Kind.IsNull() && !plan.Kind.IsUnknown() {
		k := platformapi.CreateTenantRequestKind(plan.Kind.ValueString())
		createBody.Kind = &k
	}
	if !plan.Plan.IsNull() && !plan.Plan.IsUnknown() {
		p := platformapi.CreateTenantRequestPlan(plan.Plan.ValueString())
		createBody.Plan = &p
	}
	if !plan.AuthOrgID.IsNull() && !plan.AuthOrgID.IsUnknown() {
		v := plan.AuthOrgID.ValueString()
		createBody.AuthOrgId = &v
	}

	createResp, err := r.data.Client.API().CreateTenantWithResponse(
		ctx,
		&platformapi.CreateTenantParams{
			IdempotencyKey: newIdempotencyKey(),
		},
		createBody,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create tenant", err)
		return
	}
	if err := client.CheckResponse(createResp.HTTPResponse, createResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create tenant", err)
		return
	}
	if createResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty payload after creating the tenant.",
		)
		return
	}

	tenant := *createResp.JSON201

	// Converge attributes that POST /v1/tenants does not accept directly
	// (active = false, non-default archive_retention_days) in the same apply.
	var patchBody platformapi.PatchTenantRequest
	needsPatch := false

	if !plan.Active.IsNull() && !plan.Active.IsUnknown() && plan.Active.ValueBool() != tenant.Active {
		v := plan.Active.ValueBool()
		patchBody.Active = &v
		needsPatch = true
	}
	if !plan.ArchiveRetentionDays.IsNull() && !plan.ArchiveRetentionDays.IsUnknown() && int(plan.ArchiveRetentionDays.ValueInt64()) != tenant.ArchiveRetentionDays {
		v := int(plan.ArchiveRetentionDays.ValueInt64())
		patchBody.ArchiveRetentionDays = &v
		needsPatch = true
	}

	if needsPatch {
		patchResp, patchErr := r.data.Client.API().PatchTenantWithResponse(
			ctx,
			tenant.Id,
			&platformapi.PatchTenantParams{
				IdempotencyKey: newIdempotencyKey(),
			},
			patchBody,
		)
		if patchErr == nil {
			patchErr = client.CheckResponse(patchResp.HTTPResponse, patchResp.Body)
		}
		if patchErr != nil {
			// Persist the newly created tenant in state so it is not orphaned.
			partialState := tenantResourceModel{
				Plan:                plan.Plan,
				DeactivateOnDestroy: plan.DeactivateOnDestroy,
			}
			populateTenantResourceState(&partialState, tenant)
			resp.Diagnostics.Append(resp.State.Set(ctx, &partialState)...)
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to apply initial tenant settings after creation", patchErr)
			return
		}
		if patchResp.JSON200 == nil {
			partialState := tenantResourceModel{
				Plan:                plan.Plan,
				DeactivateOnDestroy: plan.DeactivateOnDestroy,
			}
			populateTenantResourceState(&partialState, tenant)
			resp.Diagnostics.Append(resp.State.Set(ctx, &partialState)...)
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				"The Optimi Platform API returned an empty payload after updating initial tenant settings.",
			)
			return
		}
		tenant = *patchResp.JSON200
	}

	state := tenantResourceModel{
		Plan:                plan.Plan,
		DeactivateOnDestroy: plan.DeactivateOnDestroy,
	}
	populateTenantResourceState(&state, tenant)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *TenantResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state tenantResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().GetTenantWithResponse(ctx, state.ID.ValueString())
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty tenant detail payload.",
		)
		return
	}

	// Preserve client-only / create-only attributes not returned by GET /v1/tenants/{tenantId}.
	populateTenantResourceState(&state, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *TenantResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan tenantResourceModel
	var state tenantResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var patchBody platformapi.PatchTenantRequest
	hasAPIChange := false

	if !plan.DisplayName.Equal(state.DisplayName) {
		v := plan.DisplayName.ValueString()
		patchBody.DisplayName = &v
		hasAPIChange = true
	}
	if !plan.Active.Equal(state.Active) {
		v := plan.Active.ValueBool()
		patchBody.Active = &v
		hasAPIChange = true
	}
	if !plan.ArchiveRetentionDays.IsNull() && !plan.ArchiveRetentionDays.IsUnknown() && !plan.ArchiveRetentionDays.Equal(state.ArchiveRetentionDays) {
		v := int(plan.ArchiveRetentionDays.ValueInt64())
		patchBody.ArchiveRetentionDays = &v
		hasAPIChange = true
	}

	if !hasAPIChange {
		// Only client-side lifecycle settings (deactivate_on_destroy) changed.
		newState := state
		newState.DeactivateOnDestroy = plan.DeactivateOnDestroy
		resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
		return
	}

	apiResp, err := r.data.Client.API().PatchTenantWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchTenantParams{
			IdempotencyKey: newIdempotencyKey(),
		},
		patchBody,
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update tenant", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty payload after updating the tenant.",
		)
		return
	}

	newState := tenantResourceModel{
		Plan:                plan.Plan,
		DeactivateOnDestroy: plan.DeactivateOnDestroy,
	}
	populateTenantResourceState(&newState, *apiResp.JSON200)
	resp.Diagnostics.Append(resp.State.Set(ctx, &newState)...)
}

func (r *TenantResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state tenantResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	deactivate := true
	if !state.DeactivateOnDestroy.IsNull() && !state.DeactivateOnDestroy.IsUnknown() {
		deactivate = state.DeactivateOnDestroy.ValueBool()
	}

	if !deactivate {
		resp.Diagnostics.AddWarning(
			"Tenant Removed From State Without Deactivation",
			fmt.Sprintf(
				"Tenant %q (%s) was removed from OpenTofu/Terraform state without deactivating it on Optimi Platform because deactivate_on_destroy is false. Optimi Platform does not support permanently deleting tenants.",
				state.Slug.ValueString(),
				state.ID.ValueString(),
			),
		)
		return
	}

	inactive := false
	apiResp, err := r.data.Client.API().PatchTenantWithResponse(
		ctx,
		state.ID.ValueString(),
		&platformapi.PatchTenantParams{
			IdempotencyKey: newIdempotencyKey(),
		},
		platformapi.PatchTenantRequest{
			Active: &inactive,
		},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to deactivate tenant", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to deactivate tenant", err)
		return
	}
}

func (r *TenantResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := strings.TrimSpace(req.ID)
	if id == "" {
		resp.Diagnostics.AddError(
			"Invalid Import ID",
			"Expected a non-empty tenant UUID when importing optimi_tenant.",
		)
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("deactivate_on_destroy"), true)...)
}

func populateTenantResourceState(state *tenantResourceModel, detail platformapi.TenantDetail) {
	state.ID = types.StringValue(detail.Id)
	state.Slug = types.StringValue(detail.Slug)
	state.DisplayName = types.StringValue(detail.DisplayName)
	state.Kind = types.StringValue(string(detail.Kind))
	state.AuthOrgID = tenantOptionalStringValue(detail.AuthOrgId)
	state.Active = types.BoolValue(detail.Active)
	state.ArchiveRetentionDays = types.Int64Value(int64(detail.ArchiveRetentionDays))
	state.CreatedAt = tenantTimeRFC3339Value(detail.CreatedAt)
	state.UpdatedAt = tenantTimeRFC3339Value(detail.UpdatedAt)
}

func tenantOptionalStringValue(v *string) types.String {
	if v == nil || *v == "" {
		return types.StringNull()
	}
	return types.StringValue(*v)
}

func tenantTimeRFC3339Value(t *time.Time) types.String {
	if t == nil || t.IsZero() {
		return types.StringNull()
	}
	return types.StringValue(t.UTC().Format(time.RFC3339))
}

type tenantOneOfStringValidator struct {
	allowed []string
}

func tenantStringOneOf(allowed ...string) validator.String {
	return tenantOneOfStringValidator{allowed: allowed}
}

func (v tenantOneOfStringValidator) Description(_ context.Context) string {
	return fmt.Sprintf("value must be one of: %s", strings.Join(v.allowed, ", "))
}

func (v tenantOneOfStringValidator) MarkdownDescription(_ context.Context) string {
	return fmt.Sprintf("value must be one of: `%s`", strings.Join(v.allowed, "`, `"))
}

func (v tenantOneOfStringValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueString()
	if !slices.Contains(v.allowed, val) {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Attribute Value",
			fmt.Sprintf("Attribute %s must be one of [%s], got %q.", req.Path, strings.Join(v.allowed, ", "), val),
		)
	}
}

type tenantRegexStringValidator struct {
	pattern *regexp.Regexp
	message string
}

func tenantStringRegex(pattern *regexp.Regexp, message string) validator.String {
	return tenantRegexStringValidator{pattern: pattern, message: message}
}

func (v tenantRegexStringValidator) Description(_ context.Context) string {
	return v.message
}

func (v tenantRegexStringValidator) MarkdownDescription(_ context.Context) string {
	return v.message
}

func (v tenantRegexStringValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueString()
	if !v.pattern.MatchString(val) {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Attribute Value",
			fmt.Sprintf("Attribute %s %s (got %q).", req.Path, v.message, val),
		)
	}
}

type tenantNotBlankStringValidator struct{}

func tenantStringNotBlank() validator.String {
	return tenantNotBlankStringValidator{}
}

func (v tenantNotBlankStringValidator) Description(_ context.Context) string {
	return "value must not be empty or whitespace-only"
}

func (v tenantNotBlankStringValidator) MarkdownDescription(_ context.Context) string {
	return "value must not be empty or whitespace-only"
}

func (v tenantNotBlankStringValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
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

type tenantBetweenInt64Validator struct {
	min int64
	max int64
}

func tenantInt64Between(minVal, maxVal int64) validator.Int64 {
	return tenantBetweenInt64Validator{min: minVal, max: maxVal}
}

func (v tenantBetweenInt64Validator) Description(_ context.Context) string {
	return fmt.Sprintf("value must be between %d and %d", v.min, v.max)
}

func (v tenantBetweenInt64Validator) MarkdownDescription(_ context.Context) string {
	return fmt.Sprintf("value must be between `%d` and `%d`", v.min, v.max)
}

func (v tenantBetweenInt64Validator) ValidateInt64(_ context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueInt64()
	if val < v.min || val > v.max {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Attribute Value",
			fmt.Sprintf("Attribute %s must be between %d and %d, got %d.", req.Path, v.min, v.max, val),
		)
	}
}
