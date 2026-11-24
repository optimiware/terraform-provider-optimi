package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

var (
	_ datasource.DataSource              = (*TenantsDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*TenantsDataSource)(nil)
)

// TenantsDataSource lists Optimi Platform tenants visible to the caller.
type TenantsDataSource struct {
	data *ProviderData
}

type tenantsDataSourceModel struct {
	Status  types.String          `tfsdk:"status"`
	Tenants []tenantListItemModel `tfsdk:"tenants"`
}

type tenantListItemModel struct {
	ID          types.String `tfsdk:"id"`
	Slug        types.String `tfsdk:"slug"`
	DisplayName types.String `tfsdk:"display_name"`
	Kind        types.String `tfsdk:"kind"`
	Active      types.Bool   `tfsdk:"active"`
	AuthOrgID   types.String `tfsdk:"auth_org_id"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

// NewTenantsDataSource constructs a new optimi_tenants data source.
func NewTenantsDataSource() datasource.DataSource {
	return &TenantsDataSource{}
}

func (d *TenantsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenants"
}

func (d *TenantsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists Optimi Platform tenants accessible to the authenticated caller. Filtering by `inactive` or `all` requires staff access (`platform:tenancy:read-all` or `platform:admin:access`).",
		Attributes: map[string]schema.Attribute{
			"status": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Filter tenants by active status: `active` (default), `inactive`, or `all`.",
				Validators: []validator.String{
					tenantStringOneOf(
						string(platformapi.GetTenantsParamsStatusActive),
						string(platformapi.GetTenantsParamsStatusInactive),
						string(platformapi.GetTenantsParamsStatusAll),
					),
				},
			},
			"tenants": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "List of accessible tenants matching the requested status filter.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Unique UUID of the tenant.",
						},
						"slug": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Internal kebab-case tenant identifier.",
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
						"created_at": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "RFC 3339 timestamp when the tenant was created.",
						},
						"updated_at": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "RFC 3339 timestamp when the tenant was last updated.",
						},
					},
				},
			},
		},
	}
}

func (d *TenantsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *TenantsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config tenantsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	statusParam := platformapi.GetTenantsParamsStatusActive
	if !config.Status.IsNull() && !config.Status.IsUnknown() {
		statusParam = platformapi.GetTenantsParamsStatus(config.Status.ValueString())
	}

	apiResp, err := d.data.Client.API().GetTenantsWithResponse(ctx, &platformapi.GetTenantsParams{
		Status: &statusParam,
	})
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list tenants", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list tenants", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			"The Optimi Platform API returned an empty tenant list payload.",
		)
		return
	}

	items := make([]tenantListItemModel, 0, len(*apiResp.JSON200))
	for _, t := range *apiResp.JSON200 {
		kindVal := types.StringNull()
		if t.Kind != nil && *t.Kind != "" {
			kindVal = types.StringValue(string(*t.Kind))
		}
		items = append(items, tenantListItemModel{
			ID:          types.StringValue(t.Id),
			Slug:        tenantOptionalStringValue(t.Slug),
			DisplayName: types.StringValue(t.DisplayName),
			Kind:        kindVal,
			Active:      types.BoolPointerValue(t.Active),
			AuthOrgID:   tenantOptionalStringValue(t.AuthOrgId),
			CreatedAt:   tenantTimeRFC3339Value(t.CreatedAt),
			UpdatedAt:   tenantTimeRFC3339Value(t.UpdatedAt),
		})
	}

	state := tenantsDataSourceModel{
		Status:  types.StringValue(string(statusParam)),
		Tenants: items,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
