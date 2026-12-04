// Package provider implements the Optimi Platform OpenTofu/Terraform provider.
package provider

import (
	"context"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

const (
	// Environment variable fallbacks for provider configuration.
	EnvEndpoint    = "OPTIMI_ENDPOINT"
	EnvToken       = "OPTIMI_TOKEN"
	EnvTenantID    = "OPTIMI_TENANT_ID"
	EnvAuditReason = "OPTIMI_AUDIT_REASON"

	// DefaultAuditReason is sent on audited Platform mutations when no explicit
	// reason is configured on the resource or provider.
	DefaultAuditReason = "Managed by OpenTofu (terraform-provider-optimi)"

	minAuditReasonRunes = 3
	maxAuditReasonRunes = 500
)

var _ provider.Provider = (*OptimiProvider)(nil)

// ProviderData is passed to resources and data sources during Configure.
type ProviderData struct {
	Client          *client.Client
	DefaultTenantID string
	AuditReason     string
}

// OptimiProvider defines the provider implementation.
type OptimiProvider struct {
	version string
}

type optimiProviderModel struct {
	Endpoint    types.String `tfsdk:"endpoint"`
	Token       types.String `tfsdk:"token"`
	TenantID    types.String `tfsdk:"tenant_id"`
	AuditReason types.String `tfsdk:"audit_reason"`
}

// New returns a provider factory function pinned to version.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &OptimiProvider{
			version: version,
		}
	}
}

func (p *OptimiProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "optimi"
	resp.Version = p.version
}

func (p *OptimiProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manage Optimi Platform (MYO) tenants and RBAC configuration as code.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Base origin of the Optimi Platform API (e.g. `https://my.optimi.com`). Falls back to `OPTIMI_ENDPOINT`. Plain HTTP is allowed only for loopback hosts.",
			},
			"token": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "Bearer access token for the Optimi Platform `/v1` API. Falls back to `OPTIMI_TOKEN`.",
			},
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Optional default tenant UUID sent in `X-Optimi-Tenant` for tenant-scoped resources. Falls back to `OPTIMI_TENANT_ID`. Ignored on installation-wide endpoints.",
			},
			"audit_reason": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Default audit reason (3–500 characters) attached to audited Platform mutations such as role and directory changes. Falls back to `OPTIMI_AUDIT_REASON`.",
			},
		},
	}
}

func (p *OptimiProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config optimiProviderModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if config.Endpoint.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("endpoint"),
			"Unknown Optimi Platform Endpoint",
			"The provider cannot build an API client because endpoint is unknown. Set a static value or OPTIMI_ENDPOINT.",
		)
	}
	if config.Token.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("token"),
			"Unknown Optimi Platform Token",
			"The provider cannot build an API client because token is unknown. Set a static value or OPTIMI_TOKEN.",
		)
	}
	if config.TenantID.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("tenant_id"),
			"Unknown Optimi Tenant ID",
			"The provider cannot configure default tenant selection because tenant_id is unknown.",
		)
	}
	if config.AuditReason.IsUnknown() {
		resp.Diagnostics.AddAttributeError(
			path.Root("audit_reason"),
			"Unknown Optimi Audit Reason",
			"The provider cannot configure default audit_reason because it is unknown.",
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := resolveString(config.Endpoint, EnvEndpoint)
	token := resolveString(config.Token, EnvToken)
	tenantID := resolveString(config.TenantID, EnvTenantID)
	auditReason := resolveString(config.AuditReason, EnvAuditReason)
	if auditReason == "" {
		auditReason = DefaultAuditReason
	}

	if endpoint == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("endpoint"),
			"Missing Optimi Platform Endpoint",
			fmt.Sprintf("Set the endpoint attribute in the provider configuration or the %s environment variable.", EnvEndpoint),
		)
	}
	if token == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("token"),
			"Missing Optimi Platform Token",
			fmt.Sprintf("Set the token attribute in the provider configuration or the %s environment variable.", EnvToken),
		)
	}
	if n := utf8.RuneCountInString(auditReason); n < minAuditReasonRunes || n > maxAuditReasonRunes {
		resp.Diagnostics.AddAttributeError(
			path.Root("audit_reason"),
			"Invalid Optimi Audit Reason",
			fmt.Sprintf("audit_reason must be between %d and %d characters (got %d).", minAuditReasonRunes, maxAuditReasonRunes, n),
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	apiClient, err := client.New(client.Config{
		Endpoint:  endpoint,
		Token:     token,
		UserAgent: "terraform-provider-optimi/" + p.version,
	})
	if err != nil {
		resp.Diagnostics.AddAttributeError(
			path.Root("endpoint"),
			"Invalid Optimi Platform Client Configuration",
			err.Error(),
		)
		return
	}

	tflog.Debug(ctx, "Configured Optimi Platform provider", map[string]any{
		"endpoint":      apiClient.BaseURL().String(),
		"has_tenant_id": tenantID != "",
		"provider_ver":  p.version,
	})

	data := &ProviderData{
		Client:          apiClient,
		DefaultTenantID: tenantID,
		AuditReason:     auditReason,
	}
	resp.DataSourceData = data
	resp.ResourceData = data
}

func (p *OptimiProvider) Resources(_ context.Context) []func() resource.Resource {
	// Keep resource constructors sorted alphabetically by Terraform type name
	// so parallel PRs merge cleanly.
	return []func() resource.Resource{
		NewHostResource,
		NewHostnameProviderResource,
		NewInvitationResource,
		NewLogSourceResource,
		NewMemberResource,
		NewMemberFeatureResource,
		NewMemberRoleResource,
		NewPlatformInvitationResource,
		NewPlatformUserAccessResource,
		NewProviderAccountResource,
		NewProviderZoneResource,
		NewRoleResource,
		NewTenantResource,
		NewTenantEntitlementResource,
		NewTenantSubscriptionResource,
	}
}

func (p *OptimiProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	// Keep data source constructors sorted alphabetically by Terraform type name
	// so parallel PRs merge cleanly.
	return []func() datasource.DataSource{
		NewCurrentUserDataSource,
		NewFeaturesDataSource,
		NewMembersDataSource,
		NewPlatformUserDataSource,
		NewRolesDataSource,
		NewScopesDataSource,
		NewTenantDataSource,
		NewTenantsDataSource,
	}
}

func resolveString(attr types.String, envKey string) string {
	if !attr.IsNull() && !attr.IsUnknown() {
		if v := strings.TrimSpace(attr.ValueString()); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv(envKey))
}
