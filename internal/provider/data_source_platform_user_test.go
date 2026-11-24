package provider

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

func TestPlatformUserDataSource(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 2, 15, 11, 30, 0, 0, time.UTC)

	aliceFull := platformapi.PlatformUser{
		Id:            "11111111-1111-1111-1111-111111111111",
		Email:         "alice@optimi.com",
		DisplayName:   "Alice Example",
		Active:        true,
		Pending:       false,
		AccessVersion: 4,
		CreatedAt:     createdAt,
		ReachAll:      false,
		StaffRoles:    []string{"support-agent", "billing-viewer"},
		Memberships: []platformapi.PlatformMembership{
			{
				MembershipId: "aaaa1111-1111-1111-1111-111111111111",
				TenantId:     "22222222-2222-2222-2222-222222222222",
				TenantSlug:   "acme-corp",
				TenantName:   "Acme Corp",
				TenantActive: true,
				Origin:       "staff",
				Active:       true,
				Roles:        []string{},
			},
			{
				MembershipId: "aaaa2222-2222-2222-2222-222222222222",
				TenantId:     "33333333-3333-3333-3333-333333333333",
				TenantSlug:   "beta-llc",
				TenantName:   "Beta LLC",
				TenantActive: true,
				Origin:       "staff",
				Active:       true,
				Roles:        []string{},
			},
			{
				MembershipId: "aaaa3333-3333-3333-3333-333333333333",
				TenantId:     "44444444-4444-4444-4444-444444444444",
				TenantSlug:   "gamma-inc",
				TenantName:   "Gamma Inc",
				TenantActive: false,
				Origin:       "invite",
				Active:       true,
				Roles:        []string{"customer-viewer", "customer-admin"},
			},
		},
		MembershipCount: 3,
	}

	// Simulate the list endpoint returning a partial match on page 1 and the exact match
	// (with truncated memberships, as Platform does when >5 memberships exist) on page 2.
	aliceListSummary := aliceFull
	aliceListSummary.Memberships = aliceFull.Memberships[:1]

	otherUser := platformapi.PlatformUser{
		Id:              "55555555-5555-5555-5555-555555555555",
		Email:           "alice+staging@optimi.com",
		DisplayName:     "Alice Staging",
		Active:          true,
		Pending:         true,
		AccessVersion:   1,
		CreatedAt:       createdAt,
		ReachAll:        true,
		StaffRoles:      []string{"platform-admin"},
		Memberships:     []platformapi.PlatformMembership{},
		MembershipCount: 0,
	}

	usersByID := map[string]platformapi.PlatformUser{
		aliceFull.Id: aliceFull,
		otherUser.Id: otherUser,
	}

	var (
		mu             sync.Mutex
		sawTenantHdr   bool
		listRequests   []string
		getRequests    []string
		seenSearchTerm string
	)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/platform/users", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Header.Get(client.TenantHeader) != "" {
			sawTenantHdr = true
		}
		search := r.URL.Query().Get("search")
		cursor := r.URL.Query().Get("cursor")
		seenSearchTerm = search
		listRequests = append(listRequests, cursor)

		if cursor == "" {
			next := "page-2"
			writeJSON(w, http.StatusOK, platformapi.PlatformUserPage{
				Items:              []platformapi.PlatformUser{otherUser},
				NextCursor:         &next,
				StaffEmailDomain:   "optimi.com",
				StaffOrganizations: []platformapi.StaffOrganization{},
			})
			return
		}
		if cursor == "page-2" {
			writeJSON(w, http.StatusOK, platformapi.PlatformUserPage{
				Items:              []platformapi.PlatformUser{aliceListSummary},
				StaffEmailDomain:   "optimi.com",
				StaffOrganizations: []platformapi.StaffOrganization{},
			})
			return
		}

		writeProblem(w, http.StatusBadRequest, "invalid_filter", "unexpected cursor")
	})
	mux.HandleFunc("GET /v1/platform/users/{userId}", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		if r.Header.Get(client.TenantHeader) != "" {
			sawTenantHdr = true
		}
		id := r.PathValue("userId")
		getRequests = append(getRequests, id)

		u, ok := usersByID[id]
		if !ok {
			writeProblem(w, http.StatusNotFound, "not_found", "platform user not found")
			return
		}
		writeJSON(w, http.StatusOK, u)
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_platform_user" "by_id" {
  user_id = "11111111-1111-1111-1111-111111111111"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "id", aliceFull.Id),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "user_id", aliceFull.Id),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "email", "alice@optimi.com"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "display_name", "Alice Example"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "active", "true"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "pending", "false"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "access_version", "4"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "reach_all", "false"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "created_at", "2026-02-15T11:30:00Z"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "staff_roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_id", "staff_roles.*", "billing-viewer"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_id", "staff_roles.*", "support-agent"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "staff_tenant_ids.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_id", "staff_tenant_ids.*", "22222222-2222-2222-2222-222222222222"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_id", "staff_tenant_ids.*", "33333333-3333-3333-3333-333333333333"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.#", "3"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.membership_id", "aaaa1111-1111-1111-1111-111111111111"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.tenant_id", "22222222-2222-2222-2222-222222222222"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.tenant_slug", "acme-corp"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.tenant_name", "Acme Corp"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.tenant_active", "true"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.origin", "staff"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.active", "true"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.0.roles.#", "0"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.2.origin", "invite"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.2.tenant_active", "false"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_id", "memberships.2.roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_id", "memberships.2.roles.*", "customer-admin"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_id", "memberships.2.roles.*", "customer-viewer"),
				),
			},
			{
				// Lookup by email with mixed case; must paginate and then call GET /v1/platform/users/{userId}
				// so all 3 memberships (and both staff_tenant_ids) are returned, not the truncated list row.
				Config: providerCfg + `
data "optimi_platform_user" "by_email" {
  email = "Alice@Optimi.COM"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_email", "id", aliceFull.Id),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_email", "user_id", aliceFull.Id),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_email", "email", "alice@optimi.com"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_email", "memberships.#", "3"),
					resource.TestCheckResourceAttr("data.optimi_platform_user.by_email", "staff_tenant_ids.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_email", "staff_tenant_ids.*", "22222222-2222-2222-2222-222222222222"),
					resource.TestCheckTypeSetElemAttr("data.optimi_platform_user.by_email", "staff_tenant_ids.*", "33333333-3333-3333-3333-333333333333"),
				),
			},
		},
	})

	mu.Lock()
	defer mu.Unlock()
	if sawTenantHdr {
		t.Fatalf("optimi_platform_user must never send %s header even when provider tenant_id is set", client.TenantHeader)
	}
	if !strings.EqualFold(seenSearchTerm, "alice@optimi.com") {
		t.Fatalf("expected search query parameter for email lookup, got %q", seenSearchTerm)
	}
	if len(listRequests) < 2 {
		t.Fatalf("expected at least 2 paginated GET /v1/platform/users calls, got %d (%v)", len(listRequests), listRequests)
	}
	if len(getRequests) < 2 {
		t.Fatalf("expected GET /v1/platform/users/{userId} to be called for both user_id and email lookups, got %d", len(getRequests))
	}
}

func TestPlatformUserDataSourceErrors(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 2, 15, 11, 30, 0, 0, time.UTC)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/platform/users", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(client.TenantHeader) != "" {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted")
			return
		}
		search := strings.ToLower(r.URL.Query().Get("search"))
		if search == "dup@optimi.com" {
			writeJSON(w, http.StatusOK, platformapi.PlatformUserPage{
				Items: []platformapi.PlatformUser{
					{
						Id:            "11111111-1111-1111-1111-111111111111",
						Email:         "dup@optimi.com",
						DisplayName:   "Dup One",
						Active:        true,
						AccessVersion: 1,
						CreatedAt:     createdAt,
						StaffRoles:    []string{},
						Memberships:   []platformapi.PlatformMembership{},
					},
					{
						Id:            "22222222-2222-2222-2222-222222222222",
						Email:         "DUP@optimi.com",
						DisplayName:   "Dup Two",
						Active:        true,
						AccessVersion: 1,
						CreatedAt:     createdAt,
						StaffRoles:    []string{},
						Memberships:   []platformapi.PlatformMembership{},
					},
				},
				StaffEmailDomain:   "optimi.com",
				StaffOrganizations: []platformapi.StaffOrganization{},
			})
			return
		}

		writeJSON(w, http.StatusOK, platformapi.PlatformUserPage{
			Items:              []platformapi.PlatformUser{},
			StaffEmailDomain:   "optimi.com",
			StaffOrganizations: []platformapi.StaffOrganization{},
		})
	})
	mux.HandleFunc("GET /v1/platform/users/{userId}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(client.TenantHeader) != "" {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted")
			return
		}
		writeProblem(w, http.StatusNotFound, "not_found", "platform user not found")
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_platform_user" "missing_id" {
  user_id = "33333333-3333-3333-3333-333333333333"
}
`,
				ExpectError: regexp.MustCompile(`HTTP 404 \(not_found\): platform user not found`),
			},
			{
				Config: providerCfg + `
data "optimi_platform_user" "missing_email" {
  email = "nobody@optimi.com"
}
`,
				ExpectError: regexp.MustCompile(`No Optimi Platform user was found with email "nobody@optimi\.com"`),
			},
			{
				Config: providerCfg + `
data "optimi_platform_user" "ambiguous_email" {
  email = "dup@optimi.com"
}
`,
				ExpectError: regexp.MustCompile(`Multiple Optimi Platform users matched email "dup@optimi\.com"`),
			},
			{
				Config: providerCfg + `
data "optimi_platform_user" "both_set" {
  user_id = "11111111-1111-1111-1111-111111111111"
  email   = "alice@optimi.com"
}
`,
				ExpectError: regexp.MustCompile(`Exactly one of user_id or email must be configured`),
			},
			{
				Config: providerCfg + `
data "optimi_platform_user" "neither_set" {}
`,
				ExpectError: regexp.MustCompile(`Exactly one of user_id or email must be configured`),
			},
			{
				Config: providerCfg + `
data "optimi_platform_user" "blank_user_id" {
  user_id = "   "
}
`,
				ExpectError: regexp.MustCompile(`Attribute user_id must not be empty or whitespace-only`),
			},
			{
				Config: providerCfg + `
data "optimi_platform_user" "blank_email" {
  email = "   "
}
`,
				ExpectError: regexp.MustCompile(`Attribute email must not be empty or whitespace-only`),
			},
		},
	})
}

func TestPlatformUserDataSourceValidateConfigUnknownValues(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ds := &PlatformUserDataSource{}

	var schemaResp datasource.SchemaResponse
	ds.Schema(ctx, datasource.SchemaRequest{}, &schemaResp)
	if schemaResp.Diagnostics.HasError() {
		t.Fatalf("Schema diagnostics: %v", schemaResp.Diagnostics)
	}

	membershipObjType := tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"membership_id": tftypes.String,
			"tenant_id":     tftypes.String,
			"tenant_slug":   tftypes.String,
			"tenant_name":   tftypes.String,
			"tenant_active": tftypes.Bool,
			"origin":        tftypes.String,
			"active":        tftypes.Bool,
			"roles":         tftypes.Set{ElementType: tftypes.String},
		},
	}

	rootType := tftypes.Object{
		AttributeTypes: map[string]tftypes.Type{
			"id":               tftypes.String,
			"user_id":          tftypes.String,
			"email":            tftypes.String,
			"display_name":     tftypes.String,
			"active":           tftypes.Bool,
			"pending":          tftypes.Bool,
			"access_version":   tftypes.Number,
			"reach_all":        tftypes.Bool,
			"staff_roles":      tftypes.Set{ElementType: tftypes.String},
			"staff_tenant_ids": tftypes.Set{ElementType: tftypes.String},
			"memberships":      tftypes.List{ElementType: membershipObjType},
			"created_at":       tftypes.String,
		},
	}

	makeConfig := func(userIDVal, emailVal tftypes.Value) tfsdk.Config {
		return tfsdk.Config{
			Schema: schemaResp.Schema,
			Raw: tftypes.NewValue(rootType, map[string]tftypes.Value{
				"id":               tftypes.NewValue(tftypes.String, nil),
				"user_id":          userIDVal,
				"email":            emailVal,
				"display_name":     tftypes.NewValue(tftypes.String, nil),
				"active":           tftypes.NewValue(tftypes.Bool, nil),
				"pending":          tftypes.NewValue(tftypes.Bool, nil),
				"access_version":   tftypes.NewValue(tftypes.Number, nil),
				"reach_all":        tftypes.NewValue(tftypes.Bool, nil),
				"staff_roles":      tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, nil),
				"staff_tenant_ids": tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, nil),
				"memberships":      tftypes.NewValue(tftypes.List{ElementType: membershipObjType}, nil),
				"created_at":       tftypes.NewValue(tftypes.String, nil),
			}),
		}
	}

	cases := []struct {
		name    string
		userID  tftypes.Value
		email   tftypes.Value
		wantErr bool
	}{
		{
			name:   "unknown user_id with null email",
			userID: tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			email:  tftypes.NewValue(tftypes.String, nil),
		},
		{
			name:   "null user_id with unknown email",
			userID: tftypes.NewValue(tftypes.String, nil),
			email:  tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
		},
		{
			name:   "both unknown during planning",
			userID: tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			email:  tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
		},
		{
			name:    "both null fails validation",
			userID:  tftypes.NewValue(tftypes.String, nil),
			email:   tftypes.NewValue(tftypes.String, nil),
			wantErr: true,
		},
		{
			name:    "both known fails validation",
			userID:  tftypes.NewValue(tftypes.String, "11111111-1111-1111-1111-111111111111"),
			email:   tftypes.NewValue(tftypes.String, "alice@optimi.com"),
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var resp datasource.ValidateConfigResponse
			ds.ValidateConfig(ctx, datasource.ValidateConfigRequest{
				Config: makeConfig(tc.userID, tc.email),
			}, &resp)
			if resp.Diagnostics.HasError() != tc.wantErr {
				t.Fatalf("HasError() = %v, want %v (diagnostics: %v)", resp.Diagnostics.HasError(), tc.wantErr, resp.Diagnostics)
			}
		})
	}
}
