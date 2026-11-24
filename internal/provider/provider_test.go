package provider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func TestProviderMetadataAndSchema(t *testing.T) {
	t.Parallel()

	p := New("0.1.0-test")()

	var metaResp provider.MetadataResponse
	p.Metadata(context.Background(), provider.MetadataRequest{}, &metaResp)
	if metaResp.TypeName != "optimi" {
		t.Fatalf("TypeName = %q, want optimi", metaResp.TypeName)
	}
	if metaResp.Version != "0.1.0-test" {
		t.Fatalf("Version = %q, want 0.1.0-test", metaResp.Version)
	}

	var schemaResp provider.SchemaResponse
	p.Schema(context.Background(), provider.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("Schema diagnostics: %v", schemaResp.Diagnostics)
	}

	for _, attr := range []string{"endpoint", "token", "tenant_id", "audit_reason"} {
		if _, ok := schemaResp.Schema.Attributes[attr]; !ok {
			t.Errorf("missing expected provider schema attribute %q", attr)
		}
	}
	if !schemaResp.Schema.Attributes["token"].IsSensitive() {
		t.Error("token attribute must be marked sensitive")
	}
}

func TestProviderConfigureFromEnv(t *testing.T) {
	t.Setenv(EnvEndpoint, "https://my.optimi.com")
	t.Setenv(EnvToken, "test-bearer-token")
	t.Setenv(EnvTenantID, "11111111-1111-1111-1111-111111111111")
	t.Setenv(EnvAuditReason, "CI provisioning run")

	p := New("test")()
	var schemaResp provider.SchemaResponse
	p.Schema(context.Background(), provider.SchemaRequest{}, &schemaResp)

	raw := tftypes.NewValue(
		tftypes.Object{
			AttributeTypes: map[string]tftypes.Type{
				"endpoint":     tftypes.String,
				"token":        tftypes.String,
				"tenant_id":    tftypes.String,
				"audit_reason": tftypes.String,
			},
		},
		map[string]tftypes.Value{
			"endpoint":     tftypes.NewValue(tftypes.String, nil),
			"token":        tftypes.NewValue(tftypes.String, nil),
			"tenant_id":    tftypes.NewValue(tftypes.String, nil),
			"audit_reason": tftypes.NewValue(tftypes.String, nil),
		},
	)

	var cfgResp provider.ConfigureResponse
	p.Configure(context.Background(), provider.ConfigureRequest{
		Config: tfsdk.Config{
			Schema: schemaResp.Schema,
			Raw:    raw,
		},
	}, &cfgResp)
	if cfgResp.Diagnostics.HasError() {
		t.Fatalf("Configure diagnostics: %v", cfgResp.Diagnostics)
	}

	data, ok := cfgResp.ResourceData.(*ProviderData)
	if !ok || data == nil || data.Client == nil {
		t.Fatalf("expected *ProviderData with initialized Client, got %#v", cfgResp.ResourceData)
	}
	if data.Client.BaseURL().String() != "https://my.optimi.com" {
		t.Errorf("BaseURL = %q", data.Client.BaseURL().String())
	}
	if data.DefaultTenantID != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("DefaultTenantID = %q", data.DefaultTenantID)
	}
	if data.AuditReason != "CI provisioning run" {
		t.Errorf("AuditReason = %q", data.AuditReason)
	}
}

func TestProviderConfigureValidationErrors(t *testing.T) {
	t.Setenv(EnvEndpoint, "")
	t.Setenv(EnvToken, "")
	t.Setenv(EnvTenantID, "")
	t.Setenv(EnvAuditReason, "ab") // too short (< 3 chars)

	p := New("test")()
	var schemaResp provider.SchemaResponse
	p.Schema(context.Background(), provider.SchemaRequest{}, &schemaResp)

	raw := tftypes.NewValue(
		tftypes.Object{
			AttributeTypes: map[string]tftypes.Type{
				"endpoint":     tftypes.String,
				"token":        tftypes.String,
				"tenant_id":    tftypes.String,
				"audit_reason": tftypes.String,
			},
		},
		map[string]tftypes.Value{
			"endpoint":     tftypes.NewValue(tftypes.String, nil),
			"token":        tftypes.NewValue(tftypes.String, nil),
			"tenant_id":    tftypes.NewValue(tftypes.String, nil),
			"audit_reason": tftypes.NewValue(tftypes.String, nil),
		},
	)

	var cfgResp provider.ConfigureResponse
	p.Configure(context.Background(), provider.ConfigureRequest{
		Config: tfsdk.Config{
			Schema: schemaResp.Schema,
			Raw:    raw,
		},
	}, &cfgResp)
	if !cfgResp.Diagnostics.HasError() {
		t.Fatal("expected Configure validation errors, got none")
	}
	if cfgResp.Diagnostics.ErrorsCount() != 3 {
		t.Errorf("ErrorsCount = %d, want 3 (endpoint, token, audit_reason)", cfgResp.Diagnostics.ErrorsCount())
	}
}

func TestProtocol6ServerFactory(t *testing.T) {
	t.Parallel()

	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatalf("NewProtocol6WithError() error = %v", err)
	}
	if server == nil {
		t.Fatal("expected non-nil Protocol 6 provider server")
	}
}
