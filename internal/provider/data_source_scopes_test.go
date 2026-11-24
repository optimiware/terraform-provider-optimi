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

func TestScopesDataSource_ListAndOmitTenantHeader(t *testing.T) {
	t.Parallel()

	const defaultTenantID = "11111111-1111-1111-1111-111111111111"

	var (
		mu             sync.Mutex
		requestCount   int
		sawTenantHdr   bool
		sawBadAuthHdr  bool
		returnedScopes = []platformapi.Scope{
			{
				Name:        "analytics:logs:read",
				Description: "Read analytics dashboards and logs.",
				Audience:    platformapi.ScopeAudienceAny,
			},
			{
				Name:        "platform:admin:access",
				Description: "Administer Optimi Platform configuration and roles.",
				Audience:    platformapi.ScopeAudienceStaff,
			},
			{
				Name:        "tenancy:members:manage",
				Description: "Manage tenant memberships and role assignments.",
				Audience:    platformapi.ScopeAudienceAny,
			},
		}
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/scopes", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestCount++
		if len(r.Header.Values(client.TenantHeader)) > 0 {
			sawTenantHdr = true
		}
		if r.Header.Get("Authorization") != "Bearer "+testBearerToken {
			sawBadAuthHdr = true
		}
		mu.Unlock()

		if len(r.Header.Values(client.TenantHeader)) > 0 {
			http.Error(w, "role management takes no tenant selection", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, returnedScopes)
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_scopes" "all" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.#", "3"),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.0.name", "analytics:logs:read"),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.0.description", "Read analytics dashboards and logs."),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.0.audience", "any"),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.1.name", "platform:admin:access"),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.1.description", "Administer Optimi Platform configuration and roles."),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.1.audience", "staff"),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.2.name", "tenancy:members:manage"),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.2.description", "Manage tenant memberships and role assignments."),
					resource.TestCheckResourceAttr("data.optimi_scopes.all", "scopes.2.audience", "any"),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if requestCount == 0 {
		t.Fatal("expected at least one GET /v1/scopes request")
	}
	if sawTenantHdr {
		t.Fatalf("GET /v1/scopes must never send %s header even when provider tenant_id is set", client.TenantHeader)
	}
	if sawBadAuthHdr {
		t.Fatal("expected Authorization bearer token on GET /v1/scopes")
	}
}

func TestScopesDataSource_EmptyList(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/scopes", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []platformapi.Scope{})
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_scopes" "empty" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_scopes.empty", "scopes.#", "0"),
				),
			},
		},
	})
}

func TestScopesDataSource_ErrorHandling(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/scopes", func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusForbidden, "forbidden", "platform:admin:access with platform-wide reach is required")
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_scopes" "denied" {}
`,
				ExpectError: regexp.MustCompile(`(?s)HTTP 403 \(forbidden\):.*platform:admin:access`),
			},
		},
	})
}
