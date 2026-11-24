package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ datasource.DataSource                   = (*TenantDataSource)(nil)
	_ datasource.DataSourceWithConfigure      = (*TenantDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*TenantDataSource)(nil)
)

// TenantDataSource reads full details for a single Optimi Platform tenant by ID or slug.
type TenantDataSource struct {
	data *ProviderData
}

type tenantDataSourceModel struct {
	ID                   types.String `tfsdk:"id"`
	Slug                 types.String `tfsdk:"slug"`
	DisplayName          types.String `tfsdk:"display_name"`
	Kind                 types.String `tfsdk:"kind"`
	Active               types.Bool   `tfsdk:"active"`
	AuthOrgID            types.String `tfsdk:"auth_org_id"`
	ArchiveRetentionDays types.Int64  `tfsdk:"archive_retention_days"`
	CreatedAt            types.String `tfsdk:"created_at"`
	UpdatedAt            types.String `tfsdk:"updated_at"`
}

// NewTenantDataSource constructs a new optimi_tenant data source.
func NewTenantDataSource() datasource.DataSource {
	return &TenantDataSource{}
}

func (d *TenantDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenant"
}

func (d *TenantDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads full details for a single Optimi Platform tenant by `id` or `slug`. Specify exactly one of `id` or `slug`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Unique UUID of the tenant to look up. Exactly one of `id` or `slug` must be specified.",
			},
			"slug": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Internal kebab-case slug of the tenant to look up. Exactly one of `id` or `slug` must be specified. Lookup by slug queries `GET /v1/tenants?status=all` before reading full tenant details.",
			},
			"display_name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Human-readable display name of the tenant.",
			},
			"kind": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Organization kind (`customer` or `operator`).",
			},
			"active": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the tenant is currently active.",
			},
			"auth_org_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Optional Auth0 organization identifier linked to this tenant.",
			},
			"archive_retention_days": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Number of days the archive retains raw request fields for this tenant.",
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the tenant was created.",
			},
			"updated_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the tenant was last updated.",
			},
		},
	}
}

func (d *TenantDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *TenantDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var config tenantDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	idSet := !config.ID.IsNull() && !config.ID.IsUnknown()
	slugSet := !config.Slug.IsNull() && !config.Slug.IsUnknown()

	if idSet && slugSet {
		resp.Diagnostics.AddError(
			"Invalid Attribute Combination",
			"Exactly one of id or slug must be configured for data.optimi_tenant, but both were specified.",
		)
		return
	}

	if !idSet && !slugSet && !config.ID.IsUnknown() && !config.Slug.IsUnknown() {
		resp.Diagnostics.AddError(
			"Missing Required Attribute",
			"Exactly one of id or slug must be configured for data.optimi_tenant.",
		)
		return
	}

	if idSet && strings.TrimSpace(config.ID.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("id"),
			"Invalid Attribute Value",
			"Attribute id must not be empty or whitespace-only.",
		)
	}
	if slugSet && strings.TrimSpace(config.Slug.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("slug"),
			"Invalid Attribute Value",
			"Attribute slug must not be empty or whitespace-only.",
		)
	}
}

func (d *TenantDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config tenantDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	idSet := !config.ID.IsNull() && !config.ID.IsUnknown()
	slugSet := !config.Slug.IsNull() && !config.Slug.IsUnknown()
	if idSet == slugSet {
		resp.Diagnostics.AddError(
			"Invalid Attribute Combination",
			"Exactly one of id or slug must be configured for data.optimi_tenant.",
		)
		return
	}

	var tenantID string
	if idSet {
		tenantID = strings.TrimSpace(config.ID.ValueString())
		if tenantID == "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("id"),
				"Invalid Attribute Value",
				"Attribute id must not be empty or whitespace-only.",
			)
			return
		}
	} else {
		slug := strings.TrimSpace(config.Slug.ValueString())
		if slug == "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("slug"),
				"Invalid Attribute Value",
				"Attribute slug must not be empty or whitespace-only.",
			)
			return
		}

		allStatus := platformapi.GetTenantsParamsStatusAll
		listResp, err := d.data.Client.API().GetTenantsWithResponse(ctx, &platformapi.GetTenantsParams{
			Status: &allStatus,
		})
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list tenants for slug lookup", err)
			return
		}
		if err := client.CheckResponse(listResp.HTTPResponse, listResp.Body); err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list tenants for slug lookup", err)
			return
		}
		if listResp.JSON200 == nil {
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				"The Optimi Platform API returned an empty tenant list payload.",
			)
			return
		}

		for _, item := range *listResp.JSON200 {
			if item.Slug != nil && *item.Slug == slug {
				tenantID = item.Id
				break
			}
		}
		if tenantID == "" {
			resp.Diagnostics.AddError(
				"Tenant Not Found",
				fmt.Sprintf("No Optimi Platform tenant was found with slug %q.", slug),
			)
			return
		}
	}

	detailResp, err := d.data.Client.API().GetTenantWithResponse(ctx, tenantID)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant", err)
		return
	}
	if err := client.CheckResponse(detailResp.HTTPResponse, detailResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read tenant", err)
		return
	}
	if detailResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty tenant detail payload.",
		)
		return
	}

	detail := *detailResp.JSON200
	state := tenantDataSourceModel{
		ID:                   types.StringValue(detail.Id),
		Slug:                 types.StringValue(detail.Slug),
		DisplayName:          types.StringValue(detail.DisplayName),
		Kind:                 types.StringValue(string(detail.Kind)),
		Active:               types.BoolValue(detail.Active),
		AuthOrgID:            tenantOptionalStringValue(detail.AuthOrgId),
		ArchiveRetentionDays: types.Int64Value(int64(detail.ArchiveRetentionDays)),
		CreatedAt:            tenantTimeRFC3339Value(detail.CreatedAt),
		UpdatedAt:            tenantTimeRFC3339Value(detail.UpdatedAt),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
