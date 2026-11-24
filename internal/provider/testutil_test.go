package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

const (
	envTfAccTerraformPath    = "TF_ACC_TERRAFORM_PATH"
	envTfAccTerraformVersion = "TF_ACC_TERRAFORM_VERSION"
	testBearerToken          = "test-token"
)

// TestMain configures terraform-plugin-testing to use OpenTofu (tofu) by
// default when available on PATH and neither TF_ACC_TERRAFORM_PATH nor
// TF_ACC_TERRAFORM_VERSION is explicitly set. When running against tofu, it
// also sets TF_ACC_PROVIDER_HOST and TF_ACC_PROVIDER_NAMESPACE (when unset) so
// reattach provider addresses use registry.opentofu.org/optimiware/optimi
// instead of the legacy registry.terraform.io/-/... address rejected by
// OpenTofu. When tofu is absent (for example in CI jobs that ship terraform),
// terraform-plugin-testing uses its standard CLI discovery.
func TestMain(m *testing.M) {
	tfPath := os.Getenv(envTfAccTerraformPath)
	if tfPath == "" && os.Getenv(envTfAccTerraformVersion) == "" {
		if tofuPath, err := exec.LookPath("tofu"); err == nil {
			tfPath = tofuPath
			_ = os.Setenv(envTfAccTerraformPath, tofuPath)
		}
	}
	if tfPath != "" && strings.EqualFold(strings.TrimSuffix(filepath.Base(tfPath), filepath.Ext(tfPath)), "tofu") {
		if os.Getenv(resource.EnvTfAccProviderHost) == "" {
			_ = os.Setenv(resource.EnvTfAccProviderHost, "registry.opentofu.org")
		}
		if os.Getenv(resource.EnvTfAccProviderNamespace) == "" {
			_ = os.Setenv(resource.EnvTfAccProviderNamespace, "optimiware")
		}
	}
	os.Exit(m.Run())
}

func hclQuote(s string) string {
	escaped := strings.NewReplacer("${", "$${", "%{", "%%{").Replace(s)
	return fmt.Sprintf("%q", escaped)
}

// testProtoV6ProviderFactories returns Protocol v6 provider factories backed
// by OptimiProvider for use with terraform-plugin-testing.
func testProtoV6ProviderFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"optimi": providerserver.NewProtocol6WithError(New("test")()),
	}
}

// providerConfigHCL renders an HCL provider "optimi" block containing any
// non-empty attributes.
func providerConfigHCL(endpoint, token, tenantID, auditReason string) string {
	var b strings.Builder
	b.WriteString("provider \"optimi\" {\n")
	if endpoint != "" {
		fmt.Fprintf(&b, "  endpoint     = %s\n", hclQuote(endpoint))
	}
	if token != "" {
		fmt.Fprintf(&b, "  token        = %s\n", hclQuote(token))
	}
	if tenantID != "" {
		fmt.Fprintf(&b, "  tenant_id    = %s\n", hclQuote(tenantID))
	}
	if auditReason != "" {
		fmt.Fprintf(&b, "  audit_reason = %s\n", hclQuote(auditReason))
	}
	b.WriteString("}\n")
	return b.String()
}

// mockPlatformServer starts a loopback httptest.Server for handler, registers
// cleanup on t, and returns the server alongside a ready-to-use HCL provider
// block pointing at the server with a synthetic bearer token.
func mockPlatformServer(t *testing.T, handler http.Handler) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, providerConfigHCL(srv.URL, testBearerToken, "", "")
}

// mockPlatformServerWithTenant starts a loopback httptest.Server for handler,
// registers cleanup on t, and returns the server alongside an HCL provider
// block configured with a default tenant_id.
func mockPlatformServerWithTenant(t *testing.T, handler http.Handler, tenantID string) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv, providerConfigHCL(srv.URL, testBearerToken, tenantID, "")
}

// testAccPreCheck verifies that live acceptance test credentials are present
// before running TF_ACC=1 tests against an Optimi Platform environment.
func testAccPreCheck(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv(EnvEndpoint)) == "" {
		t.Fatalf("%s must be set for acceptance tests", EnvEndpoint)
	}
	if strings.TrimSpace(os.Getenv(EnvToken)) == "" {
		t.Fatalf("%s must be set for acceptance tests", EnvToken)
	}
}

// writeJSON writes a JSON response with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	if v == nil {
		w.WriteHeader(status)
		return
	}
	payload, err := json.Marshal(v)
	if err != nil {
		http.Error(w, fmt.Sprintf("marshal mock JSON response: %v", err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

// writeProblem writes an RFC 7807 application/problem+json response matching
// Optimi Platform error responses.
func writeProblem(w http.ResponseWriter, status int, code, detail string) {
	body := struct {
		Type   string `json:"type"`
		Title  string `json:"title"`
		Status int    `json:"status"`
		Code   string `json:"code,omitempty"`
		Detail string `json:"detail"`
	}{
		Type:   "about:blank",
		Title:  http.StatusText(status),
		Status: status,
		Code:   code,
		Detail: detail,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		http.Error(w, fmt.Sprintf("marshal mock problem response: %v", err), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}
