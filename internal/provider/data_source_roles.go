package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

var (
	_ datasource.DataSource              = (*rolesDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*rolesDataSource)(nil)
)

// NewRolesDataSource returns the optimi_roles data source implementation.
func NewRolesDataSource() datasource.DataSource {
	return &rolesDataSource{}
}

type rolesDataSource struct {
	data *ProviderData
}

type rolesDataSourceModel struct {
	Kind           types.String           `tfsdk:"kind"`
	IncludeBuiltin types.Bool             `tfsdk:"include_builtin"`
	Roles          []roleCatalogItemModel `tfsdk:"roles"`
}

type roleCatalogItemModel struct {
	Name        types.String `tfsdk:"name"`
	Kind        types.String `tfsdk:"kind"`
	Builtin     types.Bool   `tfsdk:"builtin"`
	Label       types.String `tfsdk:"label"`
	Description types.String `tfsdk:"description"`
	Scopes      types.Set    `tfsdk:"scopes"`
	Version     types.Int64  `tfsdk:"version"`
}

func (d *rolesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_roles"
}

func (d *rolesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists roles from the installation-wide Optimi Platform role catalog (`GET /v1/roles`), including built-in and custom roles. Installation-wide endpoint that omits `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"kind": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional filter to return only roles of the specified kind (`staff` or `customer`).",
				Validators: []validator.String{
					roleKindValidator{},
				},
			},
			"include_builtin": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Whether to include built-in roles in the result. Defaults to `true` when unset.",
			},
			"roles": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Roles in the Optimi Platform catalog matching the configured filters.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Immutable lowercase kebab-case role key.",
						},
						"kind": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Role family (`staff` or `customer`).",
						},
						"builtin": schema.BoolAttribute{
							Computed:            true,
							MarkdownDescription: "Whether this role is a read-only built-in role shipped with Optimi Platform.",
						},
						"label": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable display name for the role.",
						},
						"description": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable description of the role.",
						},
						"scopes": schema.SetAttribute{
							ElementType:         types.StringType,
							Computed:            true,
							MarkdownDescription: "Set of registered scopes granted by the role.",
						},
						"version": schema.Int64Attribute{
							Computed:            true,
							MarkdownDescription: "Optimistic concurrency version of the role.",
						},
					},
				},
			},
		},
	}
}

func (d *rolesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *rolesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil || d.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_roles. Please report this issue to the provider developers.",
		)
		return
	}

	var state rolesDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	includeBuiltin := true
	if !state.IncludeBuiltin.IsNull() && !state.IncludeBuiltin.IsUnknown() {
		includeBuiltin = state.IncludeBuiltin.ValueBool()
	}

	kindFilter := ""
	if !state.Kind.IsNull() && !state.Kind.IsUnknown() {
		kindFilter = state.Kind.ValueString()
	}

	apiResp, err := d.data.Client.API().ListRolesWithResponse(ctx)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list Optimi roles", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list Optimi roles", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"GET /v1/roles returned a successful status without a JSON role list.",
		)
		return
	}

	items := make([]roleCatalogItemModel, 0, len(*apiResp.JSON200))
	for _, role := range *apiResp.JSON200 {
		if !includeBuiltin && role.Builtin {
			continue
		}
		if kindFilter != "" && string(role.Kind) != kindFilter {
			continue
		}

		scopes := sortedSliceToStringSet(ctx, role.Scopes, &resp.Diagnostics)
		if resp.Diagnostics.HasError() {
			return
		}

		items = append(items, roleCatalogItemModel{
			Name:        types.StringValue(role.Name),
			Kind:        types.StringValue(string(role.Kind)),
			Builtin:     types.BoolValue(role.Builtin),
			Label:       types.StringValue(role.Label),
			Description: types.StringValue(role.Description),
			Scopes:      scopes,
			Version:     types.Int64Value(int64(role.Version)),
		})
	}

	state.Roles = items
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
