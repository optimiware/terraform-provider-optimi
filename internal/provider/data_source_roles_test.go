package provider

import (
	"net/http"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

func TestRolesDataSource_ListAndFilter(t *testing.T) {
	t.Parallel()

	const defaultTenantID = "22222222-2222-2222-2222-222222222222"

	catalog := []platformapi.Role{
		{
			Name:        "platform-admin",
			Kind:        platformapi.RoleKindStaff,
			Builtin:     true,
			Label:       "Platform Administrator",
			Description: "Full installation administration.",
			Scopes:      []string{"platform:admin:access", "tenancy:members:manage"},
			Version:     1,
		},
		{
			Name:        "customer-viewer",
			Kind:        platformapi.RoleKindCustomer,
			Builtin:     true,
			Label:       "Customer Viewer",
			Description: "Read-only customer access.",
			Scopes:      []string{"analytics:logs:read"},
			Version:     1,
		},
		{
			Name:        "analytics-custom",
			Kind:        platformapi.RoleKindCustomer,
			Builtin:     false,
			Label:       "Analytics Custom",
			Description: "Custom analytics reader.",
			Scopes:      []string{"analytics:export:read", "analytics:logs:read"},
			Version:     3,
		},
		{
			Name:        "support-specialist",
			Kind:        platformapi.RoleKindStaff,
			Builtin:     false,
			Label:       "Support Specialist",
			Description: "",
			Scopes:      []string{"support:tickets:read"},
			Version:     2,
		},
	}

	var (
		mu           sync.Mutex
		requestCount int
		sawTenantHdr bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/roles", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestCount++
		if len(r.Header.Values(client.TenantHeader)) > 0 {
			sawTenantHdr = true
		}
		mu.Unlock()

		if len(r.Header.Values(client.TenantHeader)) > 0 {
			http.Error(w, "role catalog takes no tenant selection", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, catalog)
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_roles" "all" {}

data "optimi_roles" "customer_only" {
  kind = "customer"
}

data "optimi_roles" "custom_only" {
  include_builtin = false
}

data "optimi_roles" "custom_staff" {
  kind            = "staff"
  include_builtin = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					// All roles (default include_builtin = true).
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.#", "4"),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.name", "platform-admin"),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.kind", "staff"),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.builtin", "true"),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.label", "Platform Administrator"),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.description", "Full installation administration."),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.version", "1"),
					resource.TestCheckResourceAttr("data.optimi_roles.all", "roles.0.scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_roles.all", "roles.0.scopes.*", "platform:admin:access"),
					resource.TestCheckTypeSetElemAttr("data.optimi_roles.all", "roles.0.scopes.*", "tenancy:members:manage"),

					// Filtered by kind = "customer".
					resource.TestCheckResourceAttr("data.optimi_roles.customer_only", "roles.#", "2"),
					resource.TestCheckResourceAttr("data.optimi_roles.customer_only", "roles.0.name", "customer-viewer"),
					resource.TestCheckResourceAttr("data.optimi_roles.customer_only", "roles.0.builtin", "true"),
					resource.TestCheckResourceAttr("data.optimi_roles.customer_only", "roles.1.name", "analytics-custom"),
					resource.TestCheckResourceAttr("data.optimi_roles.customer_only", "roles.1.builtin", "false"),
					resource.TestCheckResourceAttr("data.optimi_roles.customer_only", "roles.1.version", "3"),
					resource.TestCheckTypeSetElemAttr("data.optimi_roles.customer_only", "roles.1.scopes.*", "analytics:export:read"),
					resource.TestCheckTypeSetElemAttr("data.optimi_roles.customer_only", "roles.1.scopes.*", "analytics:logs:read"),

					// Filtered by include_builtin = false.
					resource.TestCheckResourceAttr("data.optimi_roles.custom_only", "roles.#", "2"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_only", "roles.0.name", "analytics-custom"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_only", "roles.1.name", "support-specialist"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_only", "roles.1.description", ""),

					// Combined filter: kind = "staff" + include_builtin = false.
					resource.TestCheckResourceAttr("data.optimi_roles.custom_staff", "roles.#", "1"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_staff", "roles.0.name", "support-specialist"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_staff", "roles.0.kind", "staff"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_staff", "roles.0.builtin", "false"),
					resource.TestCheckResourceAttr("data.optimi_roles.custom_staff", "roles.0.version", "2"),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if requestCount == 0 {
		t.Fatal("expected at least one GET /v1/roles request")
	}
	if sawTenantHdr {
		t.Fatalf("GET /v1/roles must never send %s header even when provider tenant_id is set", client.TenantHeader)
	}
}

func TestRolesDataSource_ValidationAndErrors(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/roles", func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusUnauthorized, "unauthorized", "bearer token expired")
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_roles" "invalid_kind" {
  kind = "operator"
}
`,
				ExpectError: regexp.MustCompile(`Invalid Role Kind`),
			},
			{
				Config: providerCfg + `
data "optimi_roles" "unauth" {}
`,
				ExpectError: regexp.MustCompile(`(?s)HTTP 401 \(unauthorized\):.*bearer token expired`),
			},
		},
	})
}
