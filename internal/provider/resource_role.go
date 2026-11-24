package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

const (
	roleNameMaxLength        = 63
	roleLabelMinLength       = 1
	roleLabelMaxLength       = 80
	roleDescriptionMaxLength = 500
)

var (
	roleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

	_ resource.Resource                = (*roleResource)(nil)
	_ resource.ResourceWithConfigure   = (*roleResource)(nil)
	_ resource.ResourceWithImportState = (*roleResource)(nil)
)

// NewRoleResource returns the optimi_role resource implementation.
func NewRoleResource() resource.Resource {
	return &roleResource{}
}

type roleResource struct {
	data *ProviderData
}

type roleResourceModel struct {
	Name        types.String `tfsdk:"name"`
	Kind        types.String `tfsdk:"kind"`
	Label       types.String `tfsdk:"label"`
	Description types.String `tfsdk:"description"`
	Scopes      types.Set    `tfsdk:"scopes"`
	AuditReason types.String `tfsdk:"audit_reason"`
	Version     types.Int64  `tfsdk:"version"`
	Builtin     types.Bool   `tfsdk:"builtin"`
}

func (r *roleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role"
}

func (r *roleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages a custom role in the installation-wide Optimi Platform RBAC catalog (`POST /v1/roles`, `PUT /v1/roles/{name}`, `DELETE /v1/roles/{name}`). Built-in roles are read-only and can be inspected with the `optimi_roles` data source. Installation-wide resource that omits `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Immutable lowercase kebab-case role key (1–63 characters, matching `^[a-z][a-z0-9]*(-[a-z0-9]+)*$`). Changing this forces a new role to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					roleNameValidator{},
				},
			},
			"kind": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Immutable role family: `staff` or `customer`. Customer roles cannot hold staff-only scopes. Changing this forces a new role to be created.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					roleKindValidator{},
				},
			},
			"label": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Human-readable display name for the role (1–80 characters).",
				Validators: []validator.String{
					stringRuneLengthValidator{min: roleLabelMinLength, max: roleLabelMaxLength, trimmed: true},
				},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				Default:             stringdefault.StaticString(""),
				MarkdownDescription: "Optional description of the role (up to 500 characters). Defaults to an empty string and is always sent on updates so clearing it works cleanly.",
				Validators: []validator.String{
					stringRuneLengthValidator{min: 0, max: roleDescriptionMaxLength, trimmed: true},
				},
			},
			"scopes": schema.SetAttribute{
				ElementType:         types.StringType,
				Required:            true,
				MarkdownDescription: "Non-empty set of registered scopes granted by this role. Customer roles cannot include `staff`-only scopes, and the caller must hold every scope being added.",
				Validators: []validator.Set{
					setSizeAtLeastValidator{min: 1},
				},
			},
			"audit_reason": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional audit reason (3–500 characters) attached to create, update, and delete requests for this role. Overrides the provider's `audit_reason` when set.",
				Validators: []validator.String{
					auditReasonValidator{},
				},
			},
			"version": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Optimistic concurrency version maintained by Optimi Platform. Increments on every update and is sent as `expectedVersion`.",
			},
			"builtin": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the role is a built-in role shipped with Optimi Platform. Custom roles managed by this resource always have `builtin = false`.",
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (r *roleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *roleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before creating optimi_role. Please report this issue to the provider developers.",
		)
		return
	}

	var plan roleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	reason := resolveAuditReason(plan.AuditReason, r.data, path.Root("audit_reason"), &resp.Diagnostics)
	scopes := stringSetToSortedSlice(ctx, plan.Scopes, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	description := ""
	if !plan.Description.IsNull() && !plan.Description.IsUnknown() {
		description = plan.Description.ValueString()
	}

	body := platformapi.CreateRoleJSONRequestBody{
		Name:        plan.Name.ValueString(),
		Kind:        platformapi.CreateRoleRequestKind(plan.Kind.ValueString()),
		Label:       plan.Label.ValueString(),
		Description: &description,
		Scopes:      scopes,
		Reason:      reason,
	}

	apiResp, err := r.data.Client.API().CreateRoleWithResponse(ctx, body)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create Optimi role", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to create Optimi role", err)
		return
	}
	if apiResp.JSON201 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"POST /v1/roles returned a successful status without a JSON role object.",
		)
		return
	}

	state := mapRoleToResourceModel(ctx, *apiResp.JSON201, plan.AuditReason, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *roleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_role. Please report this issue to the provider developers.",
		)
		return
	}

	var state roleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().ListRolesWithResponse(ctx)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi role", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi role", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"GET /v1/roles returned a successful status without a JSON role list.",
		)
		return
	}

	roleName := state.Name.ValueString()
	for _, role := range *apiResp.JSON200 {
		if role.Name == roleName {
			nextState := mapRoleToResourceModel(ctx, role, state.AuditReason, &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}
			resp.Diagnostics.Append(resp.State.Set(ctx, &nextState)...)
			return
		}
	}

	resp.State.RemoveResource(ctx)
}

func (r *roleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before updating optimi_role. Please report this issue to the provider developers.",
		)
		return
	}

	var plan roleResourceModel
	var priorState roleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &priorState)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if priorState.Version.IsNull() || priorState.Version.IsUnknown() || priorState.Version.ValueInt64() < 1 {
		resp.Diagnostics.AddError(
			"Missing Role Version",
			"The current state for optimi_role does not contain a valid version for expectedVersion. Refresh state and retry.",
		)
		return
	}

	reason := resolveAuditReason(plan.AuditReason, r.data, path.Root("audit_reason"), &resp.Diagnostics)
	scopes := stringSetToSortedSlice(ctx, plan.Scopes, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	description := ""
	if !plan.Description.IsNull() && !plan.Description.IsUnknown() {
		description = plan.Description.ValueString()
	}

	body := platformapi.ReplaceRoleJSONRequestBody{
		Label:           plan.Label.ValueString(),
		Description:     description,
		Scopes:          scopes,
		ExpectedVersion: int(priorState.Version.ValueInt64()),
		Reason:          reason,
	}

	apiResp, err := r.data.Client.API().ReplaceRoleWithResponse(ctx, plan.Name.ValueString(), body)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi role", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to update Optimi role", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"PUT /v1/roles/{name} returned a successful status without a JSON role object.",
		)
		return
	}

	state := mapRoleToResourceModel(ctx, *apiResp.JSON200, plan.AuditReason, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *roleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if r.data == nil || r.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before deleting optimi_role. Please report this issue to the provider developers.",
		)
		return
	}

	var state roleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	reason := resolveAuditReason(state.AuditReason, r.data, path.Root("audit_reason"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	apiResp, err := r.data.Client.API().DeleteRoleWithResponse(
		ctx,
		state.Name.ValueString(),
		&platformapi.DeleteRoleParams{Reason: reason},
	)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete Optimi role", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		if client.IsNotFound(err) {
			return
		}
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to delete Optimi role", err)
		return
	}
}

func (r *roleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}

func mapRoleToResourceModel(ctx context.Context, role platformapi.Role, auditReason types.String, diags *diag.Diagnostics) roleResourceModel {
	scopes := sortedSliceToStringSet(ctx, role.Scopes, diags)
	return roleResourceModel{
		Name:        types.StringValue(role.Name),
		Kind:        types.StringValue(string(role.Kind)),
		Label:       types.StringValue(role.Label),
		Description: types.StringValue(role.Description),
		Scopes:      scopes,
		AuditReason: auditReason,
		Version:     types.Int64Value(int64(role.Version)),
		Builtin:     types.BoolValue(role.Builtin),
	}
}

type roleKindValidator struct{}

func (v roleKindValidator) Description(_ context.Context) string {
	return `value must be one of: "staff", "customer"`
}

func (v roleKindValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v roleKindValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueString()
	if val != string(platformapi.RoleKindStaff) && val != string(platformapi.RoleKindCustomer) {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Role Kind",
			fmt.Sprintf("Role kind must be either %q or %q (got %q).", platformapi.RoleKindStaff, platformapi.RoleKindCustomer, val),
		)
	}
}

type roleNameValidator struct{}

func (v roleNameValidator) Description(_ context.Context) string {
	return fmt.Sprintf("value must be lowercase kebab-case matching %s and at most %d characters", roleNamePattern.String(), roleNameMaxLength)
}

func (v roleNameValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v roleNameValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueString()
	if len(val) == 0 || len(val) > roleNameMaxLength || !roleNamePattern.MatchString(val) {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Role Name",
			fmt.Sprintf("Role name %q must be lowercase kebab-case matching %s and at most %d characters.", val, roleNamePattern.String(), roleNameMaxLength),
		)
	}
}

type stringRuneLengthValidator struct {
	min     int
	max     int
	trimmed bool
}

func (v stringRuneLengthValidator) Description(_ context.Context) string {
	return fmt.Sprintf("string length must be between %d and %d characters", v.min, v.max)
}

func (v stringRuneLengthValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v stringRuneLengthValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	val := req.ConfigValue.ValueString()
	if v.trimmed {
		val = strings.TrimSpace(val)
	}
	n := utf8.RuneCountInString(val)
	if n < v.min || n > v.max {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid String Length",
			fmt.Sprintf("Value length must be between %d and %d characters (got %d).", v.min, v.max, n),
		)
	}
}

type auditReasonValidator struct{}

func (v auditReasonValidator) Description(_ context.Context) string {
	return fmt.Sprintf("audit_reason must be between %d and %d characters when set", minAuditReasonRunes, maxAuditReasonRunes)
}

func (v auditReasonValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v auditReasonValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	trimmed := strings.TrimSpace(req.ConfigValue.ValueString())
	if trimmed == "" {
		return
	}
	if n := utf8.RuneCountInString(trimmed); n < minAuditReasonRunes || n > maxAuditReasonRunes {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Audit Reason",
			fmt.Sprintf("audit_reason must be between %d and %d characters (got %d).", minAuditReasonRunes, maxAuditReasonRunes, n),
		)
	}
}

type setSizeAtLeastValidator struct {
	min int
}

func (v setSizeAtLeastValidator) Description(_ context.Context) string {
	return fmt.Sprintf("set must contain at least %d element(s)", v.min)
}

func (v setSizeAtLeastValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v setSizeAtLeastValidator) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if len(req.ConfigValue.Elements()) < v.min {
		resp.Diagnostics.AddAttributeError(
			req.Path,
			"Invalid Set Size",
			fmt.Sprintf("Attribute must contain at least %d element(s), got %d.", v.min, len(req.ConfigValue.Elements())),
		)
	}
}
