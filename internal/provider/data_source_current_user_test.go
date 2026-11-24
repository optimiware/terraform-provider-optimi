package provider

import (
	"net/http"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

func TestCurrentUserDataSource_WithoutTenantID(t *testing.T) {
	t.Parallel()

	var meCalls atomic.Int32
	var accessCalls atomic.Int32
	var mode atomic.Int32 // 0 = full user, 1 = minimal user

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		meCalls.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		if vals := r.Header.Values(client.TenantHeader); len(vals) > 0 {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted on GET /v1/me")
			return
		}
		if mode.Load() == 1 {
			writeJSON(w, http.StatusOK, map[string]any{
				"subject": "auth0|minimal",
				"roles":   []string{},
				"scopes":  []string{},
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"subject":      "auth0|user-123",
			"name":         "Ada Lovelace",
			"email":        "ada@example.com",
			"organization": "11111111-1111-1111-1111-111111111111",
			"roles":        []string{"platform-admin", "customer-admin"},
			"scopes":       []string{"platform:admin:access", "tenancy:members:read"},
			"memberships": []string{
				"11111111-1111-1111-1111-111111111111",
				"22222222-2222-2222-2222-222222222222",
			},
		})
	})
	mux.HandleFunc("GET /v1/me/access", func(w http.ResponseWriter, _ *http.Request) {
		accessCalls.Add(1)
		writeProblem(w, http.StatusInternalServerError, "unexpected_call", "GET /v1/me/access should not be called without tenant_id")
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_current_user" "me" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("data.optimi_current_user.me", "tenant_id"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "subject", "auth0|user-123"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "name", "Ada Lovelace"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "email", "ada@example.com"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "organization", "11111111-1111-1111-1111-111111111111"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.me", "roles.*", "platform-admin"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.me", "roles.*", "customer-admin"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.me", "scopes.*", "platform:admin:access"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.me", "scopes.*", "tenancy:members:read"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "memberships.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.me", "memberships.*", "11111111-1111-1111-1111-111111111111"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.me", "memberships.*", "22222222-2222-2222-2222-222222222222"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "effective_scopes.#", "0"),
					resource.TestCheckResourceAttr("data.optimi_current_user.me", "offered_features.#", "0"),
				),
			},
			{
				PreConfig: func() {
					mode.Store(1)
				},
				Config: providerCfg + `
data "optimi_current_user" "minimal" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("data.optimi_current_user.minimal", "tenant_id"),
					resource.TestCheckResourceAttr("data.optimi_current_user.minimal", "subject", "auth0|minimal"),
					resource.TestCheckNoResourceAttr("data.optimi_current_user.minimal", "name"),
					resource.TestCheckNoResourceAttr("data.optimi_current_user.minimal", "email"),
					resource.TestCheckNoResourceAttr("data.optimi_current_user.minimal", "organization"),
					resource.TestCheckResourceAttr("data.optimi_current_user.minimal", "roles.#", "0"),
					resource.TestCheckResourceAttr("data.optimi_current_user.minimal", "scopes.#", "0"),
					resource.TestCheckResourceAttr("data.optimi_current_user.minimal", "memberships.#", "0"),
					resource.TestCheckResourceAttr("data.optimi_current_user.minimal", "effective_scopes.#", "0"),
					resource.TestCheckResourceAttr("data.optimi_current_user.minimal", "offered_features.#", "0"),
				),
			},
		},
	})

	if meCalls.Load() == 0 {
		t.Fatal("expected GET /v1/me to be called")
	}
	if got := accessCalls.Load(); got != 0 {
		t.Fatalf("GET /v1/me/access called %d times, want 0", got)
	}
}

func TestCurrentUserDataSource_WithExplicitTenantID(t *testing.T) {
	t.Parallel()

	const wantTenantID = "11111111-1111-1111-1111-111111111111"

	var meCalls atomic.Int32
	var accessCalls atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		meCalls.Add(1)
		if vals := r.Header.Values(client.TenantHeader); len(vals) > 0 {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted on GET /v1/me")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"subject":     "auth0|user-456",
			"name":        "Grace Hopper",
			"email":       "grace@example.com",
			"roles":       []string{"customer-admin"},
			"scopes":      []string{"tenancy:members:read", "tenancy:members:manage", "seo:spider:read"},
			"memberships": []string{wantTenantID},
		})
	})
	mux.HandleFunc("GET /v1/me/access", func(w http.ResponseWriter, r *http.Request) {
		accessCalls.Add(1)
		gotTenant := r.Header.Get(client.TenantHeader)
		if gotTenant != wantTenantID {
			writeProblem(w, http.StatusBadRequest, "wrong_tenant", "expected X-Optimi-Tenant "+wantTenantID+", got "+gotTenant)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"tenantId": wantTenantID,
			"scopes":   []string{"tenancy:members:read", "tenancy:members:manage"},
			"offered":  []string{"purge", "spider"},
		})
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_current_user" "scoped" {
  tenant_id = "` + wantTenantID + `"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_current_user.scoped", "tenant_id", wantTenantID),
					resource.TestCheckResourceAttr("data.optimi_current_user.scoped", "subject", "auth0|user-456"),
					resource.TestCheckResourceAttr("data.optimi_current_user.scoped", "name", "Grace Hopper"),
					resource.TestCheckResourceAttr("data.optimi_current_user.scoped", "email", "grace@example.com"),
					resource.TestCheckResourceAttr("data.optimi_current_user.scoped", "effective_scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.scoped", "effective_scopes.*", "tenancy:members:read"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.scoped", "effective_scopes.*", "tenancy:members:manage"),
					resource.TestCheckResourceAttr("data.optimi_current_user.scoped", "offered_features.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.scoped", "offered_features.*", "purge"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.scoped", "offered_features.*", "spider"),
				),
			},
		},
	})

	if meCalls.Load() == 0 {
		t.Fatal("expected GET /v1/me to be called")
	}
	if accessCalls.Load() == 0 {
		t.Fatal("expected GET /v1/me/access to be called")
	}
}

func TestCurrentUserDataSource_WithProviderDefaultTenantID(t *testing.T) {
	t.Parallel()

	const (
		defaultTenantID  = "11111111-1111-1111-1111-111111111111"
		overrideTenantID = "22222222-2222-2222-2222-222222222222"
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, r *http.Request) {
		if vals := r.Header.Values(client.TenantHeader); len(vals) > 0 {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted on GET /v1/me even with provider default tenant_id")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"subject":     "auth0|staff-789",
			"name":        "Staff Admin",
			"roles":       []string{"platform-admin"},
			"scopes":      []string{"platform:admin:access"},
			"memberships": []string{defaultTenantID, overrideTenantID},
		})
	})
	mux.HandleFunc("GET /v1/me/access", func(w http.ResponseWriter, r *http.Request) {
		switch tenant := r.Header.Get(client.TenantHeader); tenant {
		case defaultTenantID:
			writeJSON(w, http.StatusOK, map[string]any{
				"tenantId": defaultTenantID,
				"scopes":   []string{"platform:admin:access", "billing:customer:read"},
				"offered":  []string{"purge"},
			})
		case overrideTenantID:
			writeJSON(w, http.StatusOK, map[string]any{
				"tenantId": overrideTenantID,
				"scopes":   []string{"platform:admin:access", "seo:spider:read"},
				"offered":  []string{"spider"},
			})
		default:
			writeProblem(w, http.StatusBadRequest, "unexpected_tenant", "unexpected X-Optimi-Tenant: "+tenant)
		}
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_current_user" "inherited" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_current_user.inherited", "tenant_id", defaultTenantID),
					resource.TestCheckResourceAttr("data.optimi_current_user.inherited", "subject", "auth0|staff-789"),
					resource.TestCheckResourceAttr("data.optimi_current_user.inherited", "effective_scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.inherited", "effective_scopes.*", "platform:admin:access"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.inherited", "effective_scopes.*", "billing:customer:read"),
					resource.TestCheckResourceAttr("data.optimi_current_user.inherited", "offered_features.#", "1"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.inherited", "offered_features.*", "purge"),
				),
			},
			{
				Config: providerCfg + `
data "optimi_current_user" "override" {
  tenant_id = "` + overrideTenantID + `"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_current_user.override", "tenant_id", overrideTenantID),
					resource.TestCheckResourceAttr("data.optimi_current_user.override", "effective_scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.override", "effective_scopes.*", "platform:admin:access"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.override", "effective_scopes.*", "seo:spider:read"),
					resource.TestCheckResourceAttr("data.optimi_current_user.override", "offered_features.#", "1"),
					resource.TestCheckTypeSetElemAttr("data.optimi_current_user.override", "offered_features.*", "spider"),
				),
			},
		},
	})
}

func TestCurrentUserDataSource_Errors(t *testing.T) {
	t.Parallel()

	var failMe atomic.Bool
	failMe.Store(true)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", func(w http.ResponseWriter, _ *http.Request) {
		if failMe.Load() {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "bearer token has expired")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"subject": "auth0|user-err",
			"roles":   []string{},
			"scopes":  []string{},
		})
	})
	mux.HandleFunc("GET /v1/me/access", func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusForbidden, "tenant_forbidden", "caller does not have access to this tenant")
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_current_user" "unauth" {}
`,
				ExpectError: regexp.MustCompile(`HTTP 401 \(unauthorized\): bearer\s+token\s+has\s+expired`),
			},
			{
				PreConfig: func() {
					failMe.Store(false)
				},
				Config: providerCfg + `
data "optimi_current_user" "forbidden" {
  tenant_id = "99999999-9999-9999-9999-999999999999"
}
`,
				ExpectError: regexp.MustCompile(`HTTP 403 \(tenant_forbidden\): caller\s+does\s+not\s+have\s+access\s+to\s+this\s+tenant`),
			},
		},
	})
}
