package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

var (
	_ datasource.DataSource              = (*scopesDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*scopesDataSource)(nil)
)

// NewScopesDataSource returns the optimi_scopes data source implementation.
func NewScopesDataSource() datasource.DataSource {
	return &scopesDataSource{}
}

type scopesDataSource struct {
	data *ProviderData
}

type scopesDataSourceModel struct {
	Scopes []scopeItemModel `tfsdk:"scopes"`
}

type scopeItemModel struct {
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Audience    types.String `tfsdk:"audience"`
}

func (d *scopesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_scopes"
}

func (d *scopesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists every scope registered in the Optimi Platform installation (`GET /v1/scopes`), in registry order. Requires `platform:admin:access` with platform-wide reach and omits `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"scopes": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Registered scopes in Optimi Platform registry order.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Canonical scope identifier in `domain:resource:action` format.",
						},
						"description": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable description of what holding this scope allows.",
						},
						"audience": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Role kinds permitted to hold this scope: `staff` (staff roles only) or `any` (both staff and customer roles).",
						},
					},
				},
			},
		},
	}
}

func (d *scopesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *scopesDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil || d.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_scopes. Please report this issue to the provider developers.",
		)
		return
	}

	apiResp, err := d.data.Client.API().ListScopesWithResponse(ctx)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list Optimi scopes", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list Optimi scopes", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"GET /v1/scopes returned a successful status without a JSON scope list.",
		)
		return
	}

	scopes := make([]scopeItemModel, 0, len(*apiResp.JSON200))
	for _, s := range *apiResp.JSON200 {
		scopes = append(scopes, scopeItemModel{
			Name:        types.StringValue(s.Name),
			Description: types.StringValue(s.Description),
			Audience:    types.StringValue(string(s.Audience)),
		})
	}

	state := scopesDataSourceModel{
		Scopes: scopes,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
