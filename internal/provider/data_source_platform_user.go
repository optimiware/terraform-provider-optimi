package provider

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

const (
	platformUserListPageLimit = 100
	platformUserMaxSearchLen  = 100
)

var (
	_ datasource.DataSource                   = (*PlatformUserDataSource)(nil)
	_ datasource.DataSourceWithConfigure      = (*PlatformUserDataSource)(nil)
	_ datasource.DataSourceWithValidateConfig = (*PlatformUserDataSource)(nil)
)

// PlatformUserDataSource reads full directory details for a single Optimi Platform user
// by user_id or exact case-insensitive email.
type PlatformUserDataSource struct {
	data *ProviderData
}

type platformUserDataSourceModel struct {
	ID             types.String                  `tfsdk:"id"`
	UserID         types.String                  `tfsdk:"user_id"`
	Email          types.String                  `tfsdk:"email"`
	DisplayName    types.String                  `tfsdk:"display_name"`
	Active         types.Bool                    `tfsdk:"active"`
	Pending        types.Bool                    `tfsdk:"pending"`
	AccessVersion  types.Int64                   `tfsdk:"access_version"`
	ReachAll       types.Bool                    `tfsdk:"reach_all"`
	StaffRoles     types.Set                     `tfsdk:"staff_roles"`
	StaffTenantIDs types.Set                     `tfsdk:"staff_tenant_ids"`
	Memberships    []platformUserMembershipModel `tfsdk:"memberships"`
	CreatedAt      types.String                  `tfsdk:"created_at"`
}

type platformUserMembershipModel struct {
	MembershipID types.String `tfsdk:"membership_id"`
	TenantID     types.String `tfsdk:"tenant_id"`
	TenantSlug   types.String `tfsdk:"tenant_slug"`
	TenantName   types.String `tfsdk:"tenant_name"`
	TenantActive types.Bool   `tfsdk:"tenant_active"`
	Origin       types.String `tfsdk:"origin"`
	Active       types.Bool   `tfsdk:"active"`
	Roles        types.Set    `tfsdk:"roles"`
}

// NewPlatformUserDataSource constructs a new optimi_platform_user data source.
func NewPlatformUserDataSource() datasource.DataSource {
	return &PlatformUserDataSource{}
}

func (d *PlatformUserDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_platform_user"
}

func (d *PlatformUserDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads full directory details for a single Optimi Platform user by `user_id` or exact `email` (`GET /v1/platform/users/{userId}` and, for email lookup, `GET /v1/platform/users`). Requires `platform:admin:access` with platform-wide reach. Installation-wide data source that omits `X-Optimi-Tenant`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Unique UUID of the platform user.",
			},
			"user_id": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Unique UUID of the platform user to look up. Exactly one of `user_id` or `email` must be specified.",
			},
			"email": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Email address of the platform user to look up (case-insensitive exact match). Exactly one of `user_id` or `email` must be specified.",
			},
			"display_name": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Human-readable display name of the user.",
			},
			"active": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the user account is active (`false` while suspended; grants are preserved while suspended).",
			},
			"pending": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether the user has not yet signed in for the first time.",
			},
			"access_version": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Optimistic concurrency version maintained by Optimi Platform. Advances when account status, memberships, or role assignments change.",
			},
			"reach_all": schema.BoolAttribute{
				Computed:            true,
				MarkdownDescription: "Whether one of the user's staff roles grants read access to every customer tenant.",
			},
			"staff_roles": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Directory-wide staff roles assigned to the user.",
			},
			"staff_tenant_ids": schema.SetAttribute{
				ElementType:         types.StringType,
				Computed:            true,
				MarkdownDescription: "Customer tenant UUIDs where the user holds Staff access (`origin = \"staff\"`).",
			},
			"memberships": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Complete list of customer-tenant memberships held by the user.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"membership_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Unique UUID of the tenant membership.",
						},
						"tenant_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Unique UUID of the tenant.",
						},
						"tenant_slug": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Kebab-case slug of the tenant.",
						},
						"tenant_name": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable display name of the tenant.",
						},
						"tenant_active": schema.BoolAttribute{
							Computed:            true,
							MarkdownDescription: "Whether the tenant is currently active.",
						},
						"origin": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Membership origin (`staff` for role-less Staff access; other values denote customer memberships).",
						},
						"active": schema.BoolAttribute{
							Computed:            true,
							MarkdownDescription: "Whether the membership is currently active.",
						},
						"roles": schema.SetAttribute{
							ElementType:         types.StringType,
							Computed:            true,
							MarkdownDescription: "Customer roles held by the user in this tenant.",
						},
					},
				},
			},
			"created_at": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "RFC 3339 timestamp when the user account was created.",
			},
		},
	}
}

func (d *PlatformUserDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *PlatformUserDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var config platformUserDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	userIDSet := !config.UserID.IsNull() && !config.UserID.IsUnknown()
	emailSet := !config.Email.IsNull() && !config.Email.IsUnknown()

	if userIDSet && emailSet {
		resp.Diagnostics.AddError(
			"Invalid Attribute Combination",
			"Exactly one of user_id or email must be configured for data.optimi_platform_user, but both were specified.",
		)
		return
	}

	if !userIDSet && !emailSet && !config.UserID.IsUnknown() && !config.Email.IsUnknown() {
		resp.Diagnostics.AddError(
			"Missing Required Attribute",
			"Exactly one of user_id or email must be configured for data.optimi_platform_user.",
		)
		return
	}

	if userIDSet && strings.TrimSpace(config.UserID.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("user_id"),
			"Invalid Attribute Value",
			"Attribute user_id must not be empty or whitespace-only.",
		)
	}
	if emailSet && strings.TrimSpace(config.Email.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("email"),
			"Invalid Attribute Value",
			"Attribute email must not be empty or whitespace-only.",
		)
	}
}

func (d *PlatformUserDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	if d.data == nil || d.data.Client == nil {
		resp.Diagnostics.AddError(
			"Unconfigured Optimi Provider",
			"Expected a configured Optimi Platform client before reading optimi_platform_user. Please report this issue to the provider developers.",
		)
		return
	}

	var config platformUserDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	userIDSet := !config.UserID.IsNull() && !config.UserID.IsUnknown()
	emailSet := !config.Email.IsNull() && !config.Email.IsUnknown()
	if userIDSet == emailSet {
		resp.Diagnostics.AddError(
			"Invalid Attribute Combination",
			"Exactly one of user_id or email must be configured for data.optimi_platform_user.",
		)
		return
	}

	var userID string
	if userIDSet {
		userID = strings.TrimSpace(config.UserID.ValueString())
		if userID == "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("user_id"),
				"Invalid Attribute Value",
				"Attribute user_id must not be empty or whitespace-only.",
			)
			return
		}
	} else {
		email := strings.TrimSpace(config.Email.ValueString())
		if email == "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("email"),
				"Invalid Attribute Value",
				"Attribute email must not be empty or whitespace-only.",
			)
			return
		}

		var ok bool
		userID, ok = d.resolveUserIDByEmail(ctx, email, &resp.Diagnostics)
		if !ok {
			return
		}
	}

	detailResp, err := d.data.Client.API().GetPlatformUserWithResponse(ctx, userID)
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user", err)
		return
	}
	if err := client.CheckResponse(detailResp.HTTPResponse, detailResp.Body); err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to read Optimi platform user", err)
		return
	}
	if detailResp.JSON200 == nil {
		resp.Diagnostics.AddError(
			"Unexpected Optimi API Response",
			"GET /v1/platform/users/{userId} returned a successful status without a JSON user object.",
		)
		return
	}

	state := mapPlatformUserToDataSourceModel(ctx, *detailResp.JSON200, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (d *PlatformUserDataSource) resolveUserIDByEmail(ctx context.Context, email string, diags *diag.Diagnostics) (string, bool) {
	limit := platformapi.Limit(platformUserListPageLimit)
	var search *string
	if utf8.RuneCountInString(email) <= platformUserMaxSearchLen {
		s := email
		search = &s
	}

	var cursor *platformapi.Cursor
	seenCursors := make(map[string]struct{})
	matchedIDs := make([]string, 0, 1)
	matchedSet := make(map[string]struct{})

	for {
		listResp, err := d.data.Client.API().ListPlatformUsersWithResponse(ctx, &platformapi.ListPlatformUsersParams{
			Search: search,
			Cursor: cursor,
			Limit:  &limit,
		})
		if err != nil {
			addAPIErrorDiagnostic(diags, "Unable to list Optimi platform users for email lookup", err)
			return "", false
		}
		if err := client.CheckResponse(listResp.HTTPResponse, listResp.Body); err != nil {
			addAPIErrorDiagnostic(diags, "Unable to list Optimi platform users for email lookup", err)
			return "", false
		}
		if listResp.JSON200 == nil {
			diags.AddError(
				"Unexpected Optimi API Response",
				"GET /v1/platform/users returned a successful status without a JSON directory page.",
			)
			return "", false
		}

		page := listResp.JSON200
		for _, item := range page.Items {
			if strings.EqualFold(strings.TrimSpace(item.Email), email) {
				if _, exists := matchedSet[item.Id]; !exists {
					matchedSet[item.Id] = struct{}{}
					matchedIDs = append(matchedIDs, item.Id)
				}
			}
		}

		if page.NextCursor == nil {
			break
		}
		next := strings.TrimSpace(*page.NextCursor)
		if next == "" {
			break
		}
		if _, seen := seenCursors[next]; seen {
			diags.AddError(
				"Unexpected Pagination Loop",
				fmt.Sprintf("GET /v1/platform/users repeated pagination cursor %q while looking up email %q.", next, email),
			)
			return "", false
		}
		seenCursors[next] = struct{}{}
		c := platformapi.Cursor(next)
		cursor = &c
	}

	if len(matchedIDs) == 0 {
		diags.AddError(
			"Platform User Not Found",
			fmt.Sprintf("No Optimi Platform user was found with email %q.", email),
		)
		return "", false
	}
	if len(matchedIDs) > 1 {
		diags.AddError(
			"Ambiguous Platform User Lookup",
			fmt.Sprintf("Multiple Optimi Platform users matched email %q (%s). Specify user_id instead.", email, strings.Join(matchedIDs, ", ")),
		)
		return "", false
	}

	return matchedIDs[0], true
}

func mapPlatformUserToDataSourceModel(ctx context.Context, user platformapi.PlatformUser, diags *diag.Diagnostics) platformUserDataSourceModel {
	memberships := make([]platformUserMembershipModel, 0, len(user.Memberships))
	for _, m := range user.Memberships {
		memberships = append(memberships, platformUserMembershipModel{
			MembershipID: types.StringValue(m.MembershipId),
			TenantID:     types.StringValue(m.TenantId),
			TenantSlug:   types.StringValue(m.TenantSlug),
			TenantName:   types.StringValue(m.TenantName),
			TenantActive: types.BoolValue(m.TenantActive),
			Origin:       types.StringValue(m.Origin),
			Active:       types.BoolValue(m.Active),
			Roles:        sortedSliceToStringSet(ctx, m.Roles, diags),
		})
	}

	createdAt := types.StringNull()
	if !user.CreatedAt.IsZero() {
		createdAt = types.StringValue(user.CreatedAt.UTC().Format(time.RFC3339))
	}

	return platformUserDataSourceModel{
		ID:             types.StringValue(user.Id),
		UserID:         types.StringValue(user.Id),
		Email:          types.StringValue(user.Email),
		DisplayName:    types.StringValue(user.DisplayName),
		Active:         types.BoolValue(user.Active),
		Pending:        types.BoolValue(user.Pending),
		AccessVersion:  types.Int64Value(int64(user.AccessVersion)),
		ReachAll:       types.BoolValue(user.ReachAll),
		StaffRoles:     sortedSliceToStringSet(ctx, user.StaffRoles, diags),
		StaffTenantIDs: sortedSliceToStringSet(ctx, staffTenantIDsFromMemberships(user.Memberships), diags),
		Memberships:    memberships,
		CreatedAt:      createdAt,
	}
}

func staffTenantIDsFromMemberships(memberships []platformapi.PlatformMembership) []string {
	var ids []string
	for _, m := range memberships {
		if m.Origin == "staff" {
			ids = append(ids, m.TenantId)
		}
	}
	return ids
}
