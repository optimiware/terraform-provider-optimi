package provider

import (
	"net/http"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

func TestTenantsDataSource(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 1, 10, 8, 30, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 2, 15, 12, 45, 0, 0, time.UTC)

	slugActive := "acme-corp"
	slugInactive := "legacy-org"
	authOrgActive := "org_acme123"
	kindCustomer := platformapi.TenantKindCustomer
	kindOperator := platformapi.TenantKindOperator
	activeTrue := true
	activeFalse := false

	activeTenant := platformapi.Tenant{
		Id:          "11111111-1111-1111-1111-111111111111",
		Slug:        &slugActive,
		DisplayName: "Acme Corporation",
		Kind:        &kindCustomer,
		Active:      &activeTrue,
		AuthOrgId:   &authOrgActive,
		CreatedAt:   &createdAt,
		UpdatedAt:   &updatedAt,
	}
	inactiveTenant := platformapi.Tenant{
		Id:          "22222222-2222-2222-2222-222222222222",
		Slug:        &slugInactive,
		DisplayName: "Legacy Org",
		Kind:        &kindOperator,
		Active:      &activeFalse,
		CreatedAt:   &createdAt,
		UpdatedAt:   &updatedAt,
	}

	var (
		mu             sync.Mutex
		observedStatus []string
		sawTenantHdr   bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tenants", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		mu.Lock()
		if r.Header.Get(client.TenantHeader) != "" {
			sawTenantHdr = true
		}
		status := r.URL.Query().Get("status")
		observedStatus = append(observedStatus, status)
		mu.Unlock()

		switch status {
		case "", "active":
			writeJSON(w, http.StatusOK, []platformapi.Tenant{activeTenant})
		case "inactive":
			writeJSON(w, http.StatusOK, []platformapi.Tenant{inactiveTenant})
		case "all":
			writeJSON(w, http.StatusOK, []platformapi.Tenant{activeTenant, inactiveTenant})
		default:
			writeProblem(w, http.StatusBadRequest, "invalid_status", "unsupported status")
		}
	})

	// Configure a provider default tenant_id to prove GET /v1/tenants omits X-Optimi-Tenant.
	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_tenants" "default" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "status", "active"),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.#", "1"),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.id", activeTenant.Id),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.slug", slugActive),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.display_name", "Acme Corporation"),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.kind", "customer"),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.active", "true"),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.auth_org_id", authOrgActive),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.created_at", "2026-01-10T08:30:00Z"),
					resource.TestCheckResourceAttr("data.optimi_tenants.default", "tenants.0.updated_at", "2026-02-15T12:45:00Z"),
				),
			},
			{
				Config: providerCfg + `
data "optimi_tenants" "all" {
  status = "all"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "status", "all"),
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "tenants.#", "2"),
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "tenants.0.slug", slugActive),
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "tenants.1.id", inactiveTenant.Id),
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "tenants.1.slug", slugInactive),
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "tenants.1.kind", "operator"),
					resource.TestCheckResourceAttr("data.optimi_tenants.all", "tenants.1.active", "false"),
					resource.TestCheckNoResourceAttr("data.optimi_tenants.all", "tenants.1.auth_org_id"),
				),
			},
			{
				Config: providerCfg + `
data "optimi_tenants" "inactive" {
  status = "inactive"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_tenants.inactive", "status", "inactive"),
					resource.TestCheckResourceAttr("data.optimi_tenants.inactive", "tenants.#", "1"),
					resource.TestCheckResourceAttr("data.optimi_tenants.inactive", "tenants.0.id", inactiveTenant.Id),
					resource.TestCheckResourceAttr("data.optimi_tenants.inactive", "tenants.0.active", "false"),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if sawTenantHdr {
		t.Fatal("GET /v1/tenants unexpectedly sent X-Optimi-Tenant header")
	}
	if len(observedStatus) == 0 {
		t.Fatal("expected at least one GET /v1/tenants request")
	}
}

func TestTenantsDataSourceValidationError(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_tenants" "invalid" {
  status = "archived"
}
`,
				ExpectError: regexp.MustCompile(`must be one of \[active, inactive, all\]`),
			},
		},
	})
}

func TestTenantsDataSourceAPIError(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tenants", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(client.TenantHeader) != "" {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted")
			return
		}
		http.Error(w, "insufficient permissions", http.StatusForbidden)
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_tenants" "forbidden" {
  status = "all"
}
`,
				ExpectError: regexp.MustCompile(`HTTP 403:\s+insufficient permissions`),
			},
		},
	})
}
