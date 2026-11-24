package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

var (
	_ datasource.DataSource              = (*featuresDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*featuresDataSource)(nil)
)

// NewFeaturesDataSource returns the optimi_features data source.
func NewFeaturesDataSource() datasource.DataSource {
	return &featuresDataSource{}
}

type featuresDataSource struct {
	data *ProviderData
}

type featuresDataSourceModel struct {
	Features []featureModel `tfsdk:"features"`
}

type featureModel struct {
	Key         types.String `tfsdk:"key"`
	Label       types.String `tfsdk:"label"`
	Description types.String `tfsdk:"description"`
	Entitlement types.String `tfsdk:"entitlement"`
}

func (d *featuresDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_features"
}

func (d *featuresDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists the Optimi Platform installation feature catalog (`GET /v1/features`) in display order.",
		Attributes: map[string]schema.Attribute{
			"features": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Catalog features that can be toggled at the platform, tenant plan, or member level, in display order.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"key": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Unique feature key (for example `spider` or `purge`).",
						},
						"label": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable display label for the feature.",
						},
						"description": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Description of what the feature enables.",
						},
						"entitlement": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Plan entitlement key required by the feature, or `null` when the feature is not sold separately.",
						},
					},
				},
			},
		},
	}
}

func (d *featuresDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *featuresDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil || d.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Client",
			"The optimi_features data source cannot read without a configured provider client.",
		)
		return
	}

	apiResp, err := d.data.Client.API().ListFeaturesWithResponse(ctx)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list features", err)
		return
	}
	if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list features", err)
		return
	}
	if apiResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected API Response",
			fmt.Sprintf("Optimi Platform API returned HTTP %d from GET /v1/features without a JSON body.", apiResp.StatusCode()),
		)
		return
	}

	items := *apiResp.JSON200
	features := make([]featureModel, 0, len(items))
	for _, item := range items {
		features = append(features, featureModel{
			Key:         types.StringValue(item.Key),
			Label:       types.StringValue(item.Label),
			Description: types.StringValue(item.Description),
			Entitlement: types.StringPointerValue(item.Entitlement),
		})
	}

	state := featuresDataSourceModel{
		Features: features,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
