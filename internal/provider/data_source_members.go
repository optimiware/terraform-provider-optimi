package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

const (
	memberListPageLimit = 100
	maxMemberListPages  = 1000
)

var (
	_ datasource.DataSource              = (*MembersDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*MembersDataSource)(nil)
)

// MembersDataSource lists memberships in an Optimi Platform tenant.
type MembersDataSource struct {
	data *ProviderData
}

type membersDataSourceModel struct {
	TenantID     types.String          `tfsdk:"tenant_id"`
	IncludeStaff types.Bool            `tfsdk:"include_staff"`
	Members      []memberListItemModel `tfsdk:"members"`
}

type memberListItemModel struct {
	ID               types.String `tfsdk:"id"`
	UserID           types.String `tfsdk:"user_id"`
	Email            types.String `tfsdk:"email"`
	DisplayName      types.String `tfsdk:"display_name"`
	Origin           types.String `tfsdk:"origin"`
	Roles            types.Set    `tfsdk:"roles"`
	Status           types.String `tfsdk:"status"`
	Active           types.Bool   `tfsdk:"active"`
	CreatedAt        types.String `tfsdk:"created_at"`
	FeatureOverrides types.Int64  `tfsdk:"feature_overrides"`
}

// NewMembersDataSource constructs a new optimi_members data source.
func NewMembersDataSource() datasource.DataSource {
	return &MembersDataSource{}
}

func (d *MembersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_members"
}

func (d *MembersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists members of an Optimi Platform tenant (`GET /v1/members`). Requires `tenancy:members:read` and sends `X-Optimi-Tenant`. Setting `include_staff = true` requires a staff identity.",
		Attributes: map[string]schema.Attribute{
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Tenant UUID sent in `X-Optimi-Tenant`. Falls back to the provider's `tenant_id` (or `OPTIMI_TENANT_ID`).",
				Validators: []validator.String{
					memberIDSegmentValidator{},
				},
			},
			"include_staff": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Whether to include staff-access memberships (`origin = \"staff\"`). Defaults to `false`. Only staff callers may set this to `true`.",
			},
			"members": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Members belonging to the selected tenant across all pages.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Unique membership UUID.",
						},
						"user_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Unique Optimi Platform user UUID for this member.",
						},
						"email": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Email address of the member, if available.",
						},
						"display_name": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable display name of the member.",
						},
						"origin": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Membership provenance (`domain`, `invite`, `provisioned`, or `staff`).",
						},
						"roles": schema.SetAttribute{
							ElementType:         types.StringType,
							Computed:            true,
							MarkdownDescription: "Set of customer role names assigned to the member in this tenant.",
						},
						"status": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Membership status (`active` or `pending`).",
						},
						"active": schema.BoolAttribute{
							Computed:            true,
							MarkdownDescription: "Whether the membership is currently active.",
						},
						"created_at": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "RFC 3339 timestamp when the membership was created.",
						},
						"feature_overrides": schema.Int64Attribute{
							Computed:            true,
							MarkdownDescription: "Number of features explicitly allowed or denied for this member.",
						},
					},
				},
			},
		},
	}
}

func (d *MembersDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *MembersDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil || d.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_members. Please report this issue to the provider developers.",
		)
		return
	}

	var config membersDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(config.TenantID, d.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	includeStaff := false
	if !config.IncludeStaff.IsNull() && !config.IncludeStaff.IsUnknown() {
		includeStaff = config.IncludeStaff.ValueBool()
	}

	limit := platformapi.Limit(memberListPageLimit)
	var cursor string
	seenCursors := make(map[string]struct{})
	allMembers := make([]memberListItemModel, 0)

	for page := 0; ; page++ {
		if page >= maxMemberListPages {
			resp.Diagnostics.AddError(
				"Member Pagination Limit Exceeded",
				fmt.Sprintf("GET /v1/members exceeded %d pages without completing.", maxMemberListPages),
			)
			return
		}

		params := &platformapi.ListMembersParams{
			Limit:         &limit,
			XOptimiTenant: tenantHeader(tenantID),
		}
		if includeStaff {
			v := platformapi.IncludeStaff(true)
			params.IncludeStaff = &v
		}
		if cursor != "" {
			c := platformapi.Cursor(cursor)
			params.Cursor = &c
		}

		apiResp, err := d.data.Client.API().ListMembersWithResponse(ctx, params)
		if err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list tenant members", err)
			return
		}
		if err := client.CheckResponse(apiResp.HTTPResponse, apiResp.Body); err != nil {
			addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to list tenant members", err)
			return
		}
		if apiResp.JSON200 == nil {
			resp.Diagnostics.AddError(
				"Unexpected API Response",
				"GET /v1/members returned a successful status without a JSON member page.",
			)
			return
		}

		for _, m := range apiResp.JSON200.Items {
			roles := sortedSliceToStringSet(ctx, m.Roles, &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}
			allMembers = append(allMembers, memberListItemModel{
				ID:               types.StringValue(m.Id),
				UserID:           types.StringValue(m.UserId),
				Email:            memberOptionalStringValue(m.Email),
				DisplayName:      memberOptionalStringValue(m.DisplayName),
				Origin:           memberOptionalStringValue(m.Origin),
				Roles:            roles,
				Status:           memberStatusStringValue(m.Status),
				Active:           types.BoolValue(m.Active),
				CreatedAt:        memberTimeRFC3339Value(m.CreatedAt),
				FeatureOverrides: memberOptionalInt64Value(m.FeatureOverrides),
			})
		}

		if apiResp.JSON200.NextCursor == nil {
			break
		}
		nextCursor := strings.TrimSpace(*apiResp.JSON200.NextCursor)
		if nextCursor == "" {
			break
		}
		if _, seen := seenCursors[nextCursor]; seen {
			resp.Diagnostics.AddError(
				"Invalid Member Pagination Cursor",
				fmt.Sprintf("GET /v1/members repeated pagination cursor %q.", nextCursor),
			)
			return
		}
		seenCursors[nextCursor] = struct{}{}
		cursor = nextCursor
	}

	state := membersDataSourceModel{
		TenantID:     types.StringValue(tenantID),
		IncludeStaff: types.BoolValue(includeStaff),
		Members:      allMembers,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
