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

func TestTenantDataSource(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 3, 2, 10, 15, 0, 0, time.UTC)

	authOrg := "org_acme999"
	acmeDetail := platformapi.TenantDetail{
		Id:                   "11111111-1111-1111-1111-111111111111",
		Slug:                 "acme-corp",
		DisplayName:          "Acme Corporation",
		Kind:                 platformapi.TenantDetailKindCustomer,
		Active:               true,
		ArchiveRetentionDays: 21,
		AuthOrgId:            &authOrg,
		CreatedAt:            &createdAt,
		UpdatedAt:            &updatedAt,
	}
	inactiveDetail := platformapi.TenantDetail{
		Id:                   "22222222-2222-2222-2222-222222222222",
		Slug:                 "inactive-org",
		DisplayName:          "Inactive Org",
		Kind:                 platformapi.TenantDetailKindOperator,
		Active:               false,
		ArchiveRetentionDays: 7,
		CreatedAt:            &createdAt,
		UpdatedAt:            &updatedAt,
	}

	detailsByID := map[string]platformapi.TenantDetail{
		acmeDetail.Id:     acmeDetail,
		inactiveDetail.Id: inactiveDetail,
	}

	var (
		mu             sync.Mutex
		sawTenantHdr   bool
		listQueryParam string
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tenants", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Header.Get(client.TenantHeader) != "" {
			sawTenantHdr = true
		}
		listQueryParam = r.URL.Query().Get("status")
		mu.Unlock()

		s1 := acmeDetail.Slug
		s2 := inactiveDetail.Slug
		k1 := platformapi.TenantKindCustomer
		k2 := platformapi.TenantKindOperator
		a1 := acmeDetail.Active
		a2 := inactiveDetail.Active

		writeJSON(w, http.StatusOK, []platformapi.Tenant{
			{
				Id:          acmeDetail.Id,
				Slug:        &s1,
				DisplayName: acmeDetail.DisplayName,
				Kind:        &k1,
				Active:      &a1,
				AuthOrgId:   acmeDetail.AuthOrgId,
				CreatedAt:   acmeDetail.CreatedAt,
				UpdatedAt:   acmeDetail.UpdatedAt,
			},
			{
				Id:          inactiveDetail.Id,
				Slug:        &s2,
				DisplayName: inactiveDetail.DisplayName,
				Kind:        &k2,
				Active:      &a2,
				CreatedAt:   inactiveDetail.CreatedAt,
				UpdatedAt:   inactiveDetail.UpdatedAt,
			},
		})
	})
	mux.HandleFunc("GET /v1/tenants/{tenantId}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Header.Get(client.TenantHeader) != "" {
			sawTenantHdr = true
		}
		mu.Unlock()

		id := r.PathValue("tenantId")
		detail, ok := detailsByID[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "not_found", "tenant not found")
			return
		}
		writeJSON(w, http.StatusOK, detail)
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_tenant" "by_id" {
  id = "11111111-1111-1111-1111-111111111111"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "id", acmeDetail.Id),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "slug", "acme-corp"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "display_name", "Acme Corporation"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "kind", "customer"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "active", "true"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "auth_org_id", authOrg),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "archive_retention_days", "21"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "created_at", "2026-03-01T09:00:00Z"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_id", "updated_at", "2026-03-02T10:15:00Z"),
				),
			},
			{
				Config: providerCfg + `
data "optimi_tenant" "by_slug" {
  slug = "inactive-org"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "id", inactiveDetail.Id),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "slug", "inactive-org"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "display_name", "Inactive Org"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "kind", "operator"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "active", "false"),
					resource.TestCheckNoResourceAttr("data.optimi_tenant.by_slug", "auth_org_id"),
					resource.TestCheckResourceAttr("data.optimi_tenant.by_slug", "archive_retention_days", "7"),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if sawTenantHdr {
		t.Fatal("optimi_tenant data source unexpectedly sent X-Optimi-Tenant header")
	}
	if listQueryParam != "all" {
		t.Fatalf("expected slug lookup to request status=all, got %q", listQueryParam)
	}
}

func TestTenantDataSourceErrors(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tenants", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(client.TenantHeader) != "" {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted")
			return
		}
		writeJSON(w, http.StatusOK, []platformapi.Tenant{})
	})
	mux.HandleFunc("GET /v1/tenants/{tenantId}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(client.TenantHeader) != "" {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted")
			return
		}
		writeProblem(w, http.StatusNotFound, "not_found", "tenant not found")
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_tenant" "missing_id" {
  id = "33333333-3333-3333-3333-333333333333"
}
`,
				ExpectError: regexp.MustCompile(`HTTP 404 \(not_found\): tenant not found`),
			},
			{
				Config: providerCfg + `
data "optimi_tenant" "missing_slug" {
  slug = "does-not-exist"
}
`,
				ExpectError: regexp.MustCompile(`No Optimi Platform tenant was found with slug "does-not-exist"`),
			},
			{
				Config: providerCfg + `
data "optimi_tenant" "both_set" {
  id   = "11111111-1111-1111-1111-111111111111"
  slug = "acme-corp"
}
`,
				ExpectError: regexp.MustCompile(`Exactly one of id or slug must be configured`),
			},
			{
				Config: providerCfg + `
data "optimi_tenant" "neither_set" {}
`,
				ExpectError: regexp.MustCompile(`Exactly one of id or slug must be configured`),
			},
			{
				Config: providerCfg + `
data "optimi_tenant" "blank_id" {
  id = "   "
}
`,
				ExpectError: regexp.MustCompile(`Attribute id must not be empty or whitespace-only`),
			},
		},
	})
}
