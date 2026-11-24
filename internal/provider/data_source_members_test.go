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

func TestMembersDataSourcePaginationAndIncludeStaff(t *testing.T) {
	t.Parallel()

	const (
		defaultTenantID = "11111111-1111-1111-1111-111111111111"
		otherTenantID   = "22222222-2222-2222-2222-222222222222"
	)

	createdAt1 := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	createdAt2 := time.Date(2026, 2, 2, 10, 30, 0, 0, time.UTC)

	email1 := "alice@example.com"
	displayName1 := "Alice Example"
	originInvite := "invite"
	statusActive := platformapi.MemberStatusActive
	overrides2 := 2

	email2 := "bob@example.com"
	originDomain := "domain"
	statusPending := platformapi.MemberStatusPending
	overrides0 := 0

	emailStaff := "staff@optimi.example"
	displayNameStaff := "Staff Operator"
	originStaff := "staff"

	member1 := platformapi.Member{
		Id:               "aaaa1111-1111-1111-1111-111111111111",
		UserId:           "bbbb1111-1111-1111-1111-111111111111",
		Email:            &email1,
		DisplayName:      &displayName1,
		Origin:           &originInvite,
		Roles:            []string{"customer-admin", "custom-ops"},
		Status:           &statusActive,
		Active:           true,
		CreatedAt:        &createdAt1,
		FeatureOverrides: &overrides2,
	}
	member2 := platformapi.Member{
		Id:               "aaaa2222-2222-2222-2222-222222222222",
		UserId:           "bbbb2222-2222-2222-2222-222222222222",
		Email:            &email2,
		Origin:           &originDomain,
		Roles:            []string{"customer-viewer"},
		Status:           &statusPending,
		Active:           false,
		CreatedAt:        &createdAt2,
		FeatureOverrides: &overrides0,
	}
	staffMember := platformapi.Member{
		Id:          "aaaa3333-3333-3333-3333-333333333333",
		UserId:      "bbbb3333-3333-3333-3333-333333333333",
		Email:       &emailStaff,
		DisplayName: &displayNameStaff,
		Origin:      &originStaff,
		Roles:       []string{},
		Status:      &statusActive,
		Active:      true,
	}

	var (
		mu              sync.Mutex
		observedTenants []string
		observedPages   int
		sawIncludeStaff bool
		missingTenant   bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/members", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}

		tenant := r.Header.Get(client.TenantHeader)
		mu.Lock()
		if tenant == "" {
			missingTenant = true
			mu.Unlock()
			writeProblem(w, http.StatusForbidden, "tenant_access_denied", "X-Optimi-Tenant is required")
			return
		}
		observedTenants = append(observedTenants, tenant)
		observedPages++
		includeStaff := r.URL.Query().Get("includeStaff") == "true"
		if includeStaff {
			sawIncludeStaff = true
		}
		cursor := r.URL.Query().Get("cursor")
		mu.Unlock()

		if tenant == otherTenantID && includeStaff {
			writeJSON(w, http.StatusOK, platformapi.MemberPage{
				Items: []platformapi.Member{member1, staffMember},
			})
			return
		}

		// Two-page cursor pagination for defaultTenantID.
		switch cursor {
		case "":
			next := "cursor-page-2"
			writeJSON(w, http.StatusOK, platformapi.MemberPage{
				Items:      []platformapi.Member{member1},
				NextCursor: &next,
			})
		case "cursor-page-2":
			writeJSON(w, http.StatusOK, platformapi.MemberPage{
				Items: []platformapi.Member{member2},
			})
		default:
			writeProblem(w, http.StatusBadRequest, "invalid_cursor", "unexpected cursor")
		}
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_members" "default" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_members.default", "tenant_id", defaultTenantID),
					resource.TestCheckResourceAttr("data.optimi_members.default", "include_staff", "false"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.#", "2"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.id", member1.Id),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.user_id", member1.UserId),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.email", email1),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.display_name", displayName1),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.origin", originInvite),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_members.default", "members.0.roles.*", "customer-admin"),
					resource.TestCheckTypeSetElemAttr("data.optimi_members.default", "members.0.roles.*", "custom-ops"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.status", "active"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.active", "true"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.created_at", "2026-02-01T09:00:00Z"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.0.feature_overrides", "2"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.1.id", member2.Id),
					resource.TestCheckNoResourceAttr("data.optimi_members.default", "members.1.display_name"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.1.status", "pending"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.1.active", "false"),
					resource.TestCheckResourceAttr("data.optimi_members.default", "members.1.feature_overrides", "0"),
				),
			},
			{
				Config: providerCfg + `
data "optimi_members" "with_staff" {
  tenant_id     = "` + otherTenantID + `"
  include_staff = true
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_members.with_staff", "tenant_id", otherTenantID),
					resource.TestCheckResourceAttr("data.optimi_members.with_staff", "include_staff", "true"),
					resource.TestCheckResourceAttr("data.optimi_members.with_staff", "members.#", "2"),
					resource.TestCheckResourceAttr("data.optimi_members.with_staff", "members.1.id", staffMember.Id),
					resource.TestCheckResourceAttr("data.optimi_members.with_staff", "members.1.origin", "staff"),
					resource.TestCheckResourceAttr("data.optimi_members.with_staff", "members.1.roles.#", "0"),
					resource.TestCheckNoResourceAttr("data.optimi_members.with_staff", "members.1.created_at"),
					resource.TestCheckNoResourceAttr("data.optimi_members.with_staff", "members.1.feature_overrides"),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if missingTenant {
		t.Fatal("GET /v1/members was called without X-Optimi-Tenant")
	}
	if !sawIncludeStaff {
		t.Fatal("expected includeStaff=true query parameter to be sent")
	}
	if observedPages < 3 {
		t.Fatalf("expected at least 3 paginated requests, got %d", observedPages)
	}
}

func TestMembersDataSourceErrors(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/members", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("includeStaff") == "true" {
			writeProblem(w, http.StatusForbidden, "insufficient_scope", "staff access listing requires a staff role")
			return
		}
		// Return a looping cursor to verify loop protection.
		loop := "stuck-cursor"
		writeJSON(w, http.StatusOK, platformapi.MemberPage{
			Items:      []platformapi.Member{},
			NextCursor: &loop,
		})
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_members" "missing_tenant" {}
`,
				ExpectError: regexp.MustCompile(`Missing Tenant ID`),
			},
			{
				Config: providerCfg + `
data "optimi_members" "forbidden_staff" {
  tenant_id     = "11111111-1111-1111-1111-111111111111"
  include_staff = true
}
`,
				ExpectError: regexp.MustCompile(`HTTP 403 \(insufficient_scope\)`),
			},
			{
				Config: providerCfg + `
data "optimi_members" "loop_cursor" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
}
`,
				ExpectError: regexp.MustCompile(`repeated pagination cursor`),
			},
		},
	})
}
