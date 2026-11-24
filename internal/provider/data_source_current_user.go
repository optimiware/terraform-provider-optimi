package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ datasource.DataSource              = (*currentUserDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*currentUserDataSource)(nil)
)

// NewCurrentUserDataSource returns the optimi_current_user data source.
func NewCurrentUserDataSource() datasource.DataSource {
	return &currentUserDataSource{}
}

type currentUserDataSource struct {
	data *ProviderData
}

type currentUserDataSourceModel struct {
	TenantID        types.String `tfsdk:"tenant_id"`
	Subject         types.String `tfsdk:"subject"`
	Name            types.String `tfsdk:"name"`
	Email           types.String `tfsdk:"email"`
	Organization    types.String `tfsdk:"organization"`
	Roles           types.Set    `tfsdk:"roles"`
	Scopes          types.Set    `tfsdk:"scopes"`
	Memberships     types.Set    `tfsdk:"memberships"`
	EffectiveScopes types.Set    `tfsdk:"effective_scopes"`
	OfferedFeatures types.Set    `tfsdk:"offered_features"`
}

func (d *currentUserDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_current_user"
}

func (d *currentUserDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads the currently authenticated Optimi Platform identity (`GET /v1/me`). When `tenant_id` is configured on the data source or inherited from the provider default, it also queries `GET /v1/me/access` with `X-Optimi-Tenant` to expose tenant-specific `effective_scopes` and `offered_features`.",
		Attributes: map[string]schema.Attribute{
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Optional tenant UUID sent in `X-Optimi-Tenant` to `GET /v1/me/access` to evaluate `effective_scopes` and `offered_features`. Falls back to the provider-level `tenant_id` when configured. Never sent to `GET /v1/me`.",
			},
			"subject": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "OIDC subject identifier of the authenticated user.",
			},
			"name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Display name of the authenticated user, if available.",
			},
			"email": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Email address of the authenticated user, if available.",
			},
			"organization": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Primary or pinned organization UUID for the authenticated user, if present.",
			},
			"roles": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Union of staff roles and every tenant's role grants from the Platform authority snapshot.",
			},
			"scopes": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Union of staff scopes and every tenant's role grants. Use `effective_scopes` with `tenant_id` for per-tenant authorization decisions.",
			},
			"memberships": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Set of tenant UUIDs in which the authenticated user holds a membership.",
			},
			"effective_scopes": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Effective scopes enforced by Platform for the selected `tenant_id` (from `GET /v1/me/access`), after applying member feature overrides and platform/plan availability. Empty when no `tenant_id` is selected.",
			},
			"offered_features": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Feature keys offered by the platform and the selected tenant's plan (from `GET /v1/me/access`). Empty when no `tenant_id` is selected.",
			},
		},
	}
}

func (d *currentUserDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *currentUserDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config currentUserDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if d.data == nil || d.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Client",
			"The optimi_current_user data source cannot read without a configured provider client.",
		)
		return
	}

	userResp, err := d.data.Client.API().GetCurrentUserWithResponse(ctx)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read current user", err)
		return
	}
	if err := client.CheckResponse(userResp.HTTPResponse, userResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read current user", err)
		return
	}
	if userResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			fmt.Sprintf("Optimi Platform API returned HTTP %d from GET /v1/me without a JSON body.", userResp.StatusCode()),
		)
		return
	}

	user := userResp.JSON200

	var memberships []string
	if user.Memberships != nil {
		memberships = *user.Memberships
	}

	state := currentUserDataSourceModel{
		TenantID:        types.StringNull(),
		Subject:         types.StringValue(user.Subject),
		Name:            types.StringPointerValue(user.Name),
		Email:           types.StringNull(),
		Organization:    types.StringPointerValue(user.Organization),
		Roles:           sortedSliceToStringSet(ctx, user.Roles, &resp.Diagnostics),
		Scopes:          sortedSliceToStringSet(ctx, user.Scopes, &resp.Diagnostics),
		Memberships:     sortedSliceToStringSet(ctx, memberships, &resp.Diagnostics),
		EffectiveScopes: sortedSliceToStringSet(ctx, nil, &resp.Diagnostics),
		OfferedFeatures: sortedSliceToStringSet(ctx, nil, &resp.Diagnostics),
	}
	if user.Email != nil {
		state.Email = types.StringValue(string(*user.Email))
	}
	if resp.Diagnostics.HasError() {
		return
	}

	if tenantID := resolveOptionalTenantID(config.TenantID, d.data); tenantID != "" {
		accessResp, err := d.data.Client.API().GetCurrentAccessWithResponse(ctx, &platformapi.GetCurrentAccessParams{
			XOptimiTenant: tenantHeader(tenantID),
		})
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read current user access", err)
			return
		}
		if err := client.CheckResponse(accessResp.HTTPResponse, accessResp.Body); err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read current user access", err)
			return
		}
		if accessResp.JSON200 == nil {
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				fmt.Sprintf("Optimi Platform API returned HTTP %d from GET /v1/me/access without a JSON body.", accessResp.StatusCode()),
			)
			return
		}

		access := accessResp.JSON200
		resolvedTenantID := tenantID
		if access.TenantId != nil {
			if trimmed := strings.TrimSpace(*access.TenantId); trimmed != "" {
				resolvedTenantID = trimmed
			}
		}
		state.TenantID = types.StringValue(resolvedTenantID)
		state.EffectiveScopes = sortedSliceToStringSet(ctx, access.Scopes, &resp.Diagnostics)
		state.OfferedFeatures = sortedSliceToStringSet(ctx, access.Offered, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
