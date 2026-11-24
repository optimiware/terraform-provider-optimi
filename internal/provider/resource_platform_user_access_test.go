package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type mockPlatformUserErr struct {
	status int
	code   string
	detail string
}

type mockPlatformUserStore struct {
	mu           sync.Mutex
	users        map[string]platformapi.PlatformUser
	sawTenantHdr bool
	getCalls     []string
	patchCalls   []platformapi.PatchPlatformUserRequest
	patchRawJSON []map[string]any
	nextPatchErr *mockPlatformUserErr
}

func newMockPlatformUserStore() *mockPlatformUserStore {
	createdAt := time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC)

	return &mockPlatformUserStore{
		users: map[string]platformapi.PlatformUser{
			"11111111-1111-1111-1111-111111111111": {
				Id:            "11111111-1111-1111-1111-111111111111",
				Email:         "alice@optimi.com",
				DisplayName:   "Alice Example",
				Active:        true,
				Pending:       false,
				AccessVersion: 3,
				CreatedAt:     createdAt,
				ReachAll:      false,
				StaffRoles:    []string{},
				Memberships: []platformapi.PlatformMembership{
					{
						MembershipId: "cccc1111-1111-1111-1111-111111111111",
						TenantId:     "44444444-4444-4444-4444-444444444444",
						TenantSlug:   "customer-org",
						TenantName:   "Customer Org",
						TenantActive: true,
						Origin:       "invite",
						Active:       true,
						Roles:        []string{"customer-viewer"},
					},
				},
				MembershipCount: 1,
			},
			"22222222-2222-2222-2222-222222222222": {
				Id:              "22222222-2222-2222-2222-222222222222",
				Email:           "bob@optimi.com",
				DisplayName:     "Bob Operator",
				Active:          true,
				Pending:         false,
				AccessVersion:   2,
				CreatedAt:       createdAt,
				ReachAll:        true,
				StaffRoles:      []string{"platform-admin"},
				Memberships:     []platformapi.PlatformMembership{},
				MembershipCount: 0,
			},
		},
	}
}

func (s *mockPlatformUserStore) handler() http.Handler {
	mux := http.NewServeMux()

	checkAuthAndNoTenant := func(w http.ResponseWriter, r *http.Request) bool {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return false
		}
		if r.Header.Get(client.TenantHeader) != "" {
			s.mu.Lock()
			s.sawTenantHdr = true
			s.mu.Unlock()
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant is forbidden on /v1/platform/users")
			return false
		}
		return true
	}

	mux.HandleFunc("GET /v1/platform/users/{userId}", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuthAndNoTenant(w, r) {
			return
		}
		userID := r.PathValue("userId")

		s.mu.Lock()
		defer s.mu.Unlock()

		s.getCalls = append(s.getCalls, userID)
		u, ok := s.users[userID]
		if !ok {
			writeProblem(w, http.StatusNotFound, "not_found", "platform user not found")
			return
		}
		writeJSON(w, http.StatusOK, u)
	})

	mux.HandleFunc("PATCH /v1/platform/users/{userId}", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuthAndNoTenant(w, r) {
			return
		}
		userID := r.PathValue("userId")

		rawBytes, err := io.ReadAll(r.Body)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		var rawMap map[string]any
		if err := json.Unmarshal(rawBytes, &rawMap); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		var body platformapi.PatchPlatformUserRequest
		if err := json.Unmarshal(rawBytes, &body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.patchRawJSON = append(s.patchRawJSON, rawMap)
		s.patchCalls = append(s.patchCalls, body)

		if s.nextPatchErr != nil {
			e := s.nextPatchErr
			s.nextPatchErr = nil
			writeProblem(w, e.status, e.code, e.detail)
			return
		}

		existing, ok := s.users[userID]
		if !ok {
			writeProblem(w, http.StatusNotFound, "not_found", "platform user not found")
			return
		}
		if body.ExpectedVersion != existing.AccessVersion {
			writeProblem(
				w,
				http.StatusConflict,
				"version_conflict",
				fmt.Sprintf("this person's access changed since you opened it (expectedVersion=%d, current=%d)", body.ExpectedVersion, existing.AccessVersion),
			)
			return
		}

		updated := existing
		if body.Active != nil {
			updated.Active = *body.Active
		}

		rolesAfter := existing.StaffRoles
		if body.StaffRoles != nil {
			rolesAfter = slices.Clone(*body.StaffRoles)
			slices.Sort(rolesAfter)
			rolesAfter = slices.Compact(rolesAfter)
		}
		if body.StaffTenantIds != nil && len(*body.StaffTenantIds) > 0 && len(rolesAfter) == 0 {
			writeProblem(w, http.StatusBadRequest, "staff_role_required", "staff tenant assignments need at least one staff role")
			return
		}

		updated.StaffRoles = rolesAfter
		updated.ReachAll = slices.Contains(rolesAfter, "platform-admin")

		// Rebuild memberships: keep non-staff customer memberships intact, replace origin="staff" memberships.
		customerMemberships := make([]platformapi.PlatformMembership, 0, len(existing.Memberships))
		existingCustomerTenantIDs := make(map[string]struct{})
		existingStaffTenantIDs := make([]string, 0)
		for _, m := range existing.Memberships {
			if m.Origin == "staff" {
				existingStaffTenantIDs = append(existingStaffTenantIDs, m.TenantId)
			} else {
				customerMemberships = append(customerMemberships, m)
				existingCustomerTenantIDs[m.TenantId] = struct{}{}
			}
		}

		staffTenantsAfter := existingStaffTenantIDs
		if body.StaffTenantIds != nil {
			staffTenantsAfter = slices.Clone(*body.StaffTenantIds)
			slices.Sort(staffTenantsAfter)
			staffTenantsAfter = slices.Compact(staffTenantsAfter)
		}
		if len(rolesAfter) == 0 {
			staffTenantsAfter = nil
		}

		for _, tid := range staffTenantsAfter {
			if _, conflict := existingCustomerTenantIDs[tid]; conflict {
				writeProblem(w, http.StatusConflict, "staff_membership_conflict", "the person already has a customer membership in a requested tenant")
				return
			}
		}

		memberships := slices.Clone(customerMemberships)
		for i, tid := range staffTenantsAfter {
			memberships = append(memberships, platformapi.PlatformMembership{
				MembershipId: fmt.Sprintf("dddd0000-0000-0000-0000-%012d", i+1),
				TenantId:     tid,
				TenantSlug:   "tenant-" + tid[:8],
				TenantName:   "Tenant " + tid[:8],
				TenantActive: true,
				Origin:       "staff",
				Active:       true,
				Roles:        []string{},
			})
		}

		updated.Memberships = memberships
		updated.MembershipCount = len(memberships)
		updated.AccessVersion = existing.AccessVersion + 1

		s.users[userID] = updated
		writeJSON(w, http.StatusOK, updated)
	})

	return mux
}

func TestPlatformUserAccessResource_CRUDImportAndRevokeOnDestroy(t *testing.T) {
	t.Parallel()

	const (
		defaultTenantID = "99999999-9999-9999-9999-999999999999"
		userID          = "11111111-1111-1111-1111-111111111111"
		tenantA         = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
		tenantB         = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	)

	store := newMockPlatformUserStore()
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			// Step 1: Create grants staff_roles and staff_tenant_ids after reading initial accessVersion=3.
			{
				Config: providerCfg + `
resource "optimi_platform_user_access" "alice" {
  user_id          = "11111111-1111-1111-1111-111111111111"
  active           = true
  staff_roles      = ["support-agent", "billing-viewer"]
  staff_tenant_ids = ["bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"]
  audit_reason     = "Grant Alice scoped staff access"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "user_id", userID),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "active", "true"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "access_version", "4"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "email", "alice@optimi.com"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "display_name", "Alice Example"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "reach_all", "false"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "audit_reason", "Grant Alice scoped staff access"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "revoke_on_destroy", "true"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "staff_roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_user_access.alice", "staff_roles.*", "billing-viewer"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_user_access.alice", "staff_roles.*", "support-agent"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "staff_tenant_ids.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_user_access.alice", "staff_tenant_ids.*", tenantA),
					resource.TestCheckTypeSetElemAttr("optimi_platform_user_access.alice", "staff_tenant_ids.*", tenantB),
				),
			},
			// Step 2: Update to platform-admin (flips reach_all=true), clear staff_tenant_ids (omitted -> default []),
			// and suspend account (active=false).
			{
				Config: providerCfg + `
resource "optimi_platform_user_access" "alice" {
  user_id      = "11111111-1111-1111-1111-111111111111"
  active       = false
  staff_roles  = ["platform-admin"]
  audit_reason = "Promote to platform-admin and suspend during leave"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "active", "false"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "access_version", "5"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "reach_all", "true"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "staff_roles.#", "1"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_user_access.alice", "staff_roles.*", "platform-admin"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "staff_tenant_ids.#", "0"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "audit_reason", "Promote to platform-admin and suspend during leave"),
				),
			},
			// Step 3: Client-only update (toggle revoke_on_destroy to false) MUST NOT call PATCH or bump access_version.
			{
				Config: providerCfg + `
resource "optimi_platform_user_access" "alice" {
  user_id           = "11111111-1111-1111-1111-111111111111"
  active            = false
  staff_roles       = ["platform-admin"]
  audit_reason      = "Promote to platform-admin and suspend during leave"
  revoke_on_destroy = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "revoke_on_destroy", "false"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "access_version", "5"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "reach_all", "true"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "email", "alice@optimi.com"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "display_name", "Alice Example"),
				),
			},
			// Step 4: Toggle revoke_on_destroy back to true (still client-only, no PATCH).
			{
				Config: providerCfg + `
resource "optimi_platform_user_access" "alice" {
  user_id           = "11111111-1111-1111-1111-111111111111"
  active            = false
  staff_roles       = ["platform-admin"]
  audit_reason      = "Promote to platform-admin and suspend during leave"
  revoke_on_destroy = true
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "revoke_on_destroy", "true"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.alice", "access_version", "5"),
				),
			},
			// Step 5: ImportState by user_id.
			{
				ResourceName:                         "optimi_platform_user_access.alice",
				ImportState:                          true,
				ImportStateId:                        userID,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "user_id",
				ImportStateVerifyIgnore:              []string{"audit_reason"},
			},
		},
	})

	store.mu.Lock()
	defer store.mu.Unlock()

	if store.sawTenantHdr {
		t.Fatalf("optimi_platform_user_access must never send %s header even when provider tenant_id is set", client.TenantHeader)
	}

	// Expected PATCH calls: 1 Create + 1 Server Update + 1 Destroy Revocation = 3 total.
	if len(store.patchCalls) != 3 || len(store.patchRawJSON) != 3 {
		t.Fatalf("patchCalls = %d, want 3 (create, update, destroy revoke)", len(store.patchCalls))
	}

	// Verify Create PATCH.
	createPatch := store.patchCalls[0]
	if createPatch.ExpectedVersion != 3 {
		t.Errorf("create expectedVersion = %d, want 3", createPatch.ExpectedVersion)
	}
	if createPatch.Active == nil || !*createPatch.Active {
		t.Errorf("create active = %v, want true", createPatch.Active)
	}
	wantCreateRoles := []string{"billing-viewer", "support-agent"}
	if createPatch.StaffRoles == nil || !reflect.DeepEqual(*createPatch.StaffRoles, wantCreateRoles) {
		t.Errorf("create staffRoles = %v, want %v", createPatch.StaffRoles, wantCreateRoles)
	}
	wantCreateTenants := []string{tenantA, tenantB}
	if createPatch.StaffTenantIds == nil || !reflect.DeepEqual(*createPatch.StaffTenantIds, wantCreateTenants) {
		t.Errorf("create staffTenantIds = %v, want %v", createPatch.StaffTenantIds, wantCreateTenants)
	}
	if createPatch.Reason != "Grant Alice scoped staff access" {
		t.Errorf("create reason = %q", createPatch.Reason)
	}

	// Verify Update PATCH.
	updatePatch := store.patchCalls[1]
	if updatePatch.ExpectedVersion != 4 {
		t.Errorf("update expectedVersion = %d, want 4", updatePatch.ExpectedVersion)
	}
	if updatePatch.Active == nil || *updatePatch.Active {
		t.Errorf("update active = %v, want false", updatePatch.Active)
	}
	if updatePatch.StaffRoles == nil || !reflect.DeepEqual(*updatePatch.StaffRoles, []string{"platform-admin"}) {
		t.Errorf("update staffRoles = %v, want [platform-admin]", updatePatch.StaffRoles)
	}
	if updatePatch.StaffTenantIds == nil || len(*updatePatch.StaffTenantIds) != 0 {
		t.Errorf("update staffTenantIds = %v, want empty slice", updatePatch.StaffTenantIds)
	}

	// Verify Destroy Revoke PATCH: clears staffRoles & staffTenantIds while omitting active!
	revokePatch := store.patchCalls[2]
	if revokePatch.ExpectedVersion != 5 {
		t.Errorf("revoke expectedVersion = %d, want 5", revokePatch.ExpectedVersion)
	}
	if revokePatch.Active != nil {
		t.Errorf("revoke active = %v, want nil (omitted)", *revokePatch.Active)
	}
	if _, hasActive := store.patchRawJSON[2]["active"]; hasActive {
		t.Errorf("revoke PATCH JSON must omit 'active' field, got %v", store.patchRawJSON[2])
	}
	if revokePatch.StaffRoles == nil || len(*revokePatch.StaffRoles) != 0 {
		t.Errorf("revoke staffRoles = %v, want []", revokePatch.StaffRoles)
	}
	if revokePatch.StaffTenantIds == nil || len(*revokePatch.StaffTenantIds) != 0 {
		t.Errorf("revoke staffTenantIds = %v, want []", revokePatch.StaffTenantIds)
	}

	// Final server state: staff roles cleared, customer membership untouched, active still false!
	finalUser := store.users[userID]
	if finalUser.Active {
		t.Error("expected user.Active to remain false after revoke_on_destroy")
	}
	if len(finalUser.StaffRoles) != 0 {
		t.Errorf("expected empty StaffRoles after destroy, got %v", finalUser.StaffRoles)
	}
	if len(finalUser.Memberships) != 1 || finalUser.Memberships[0].Origin != "invite" {
		t.Errorf("expected customer membership to remain intact after destroy, got %+v", finalUser.Memberships)
	}
}

func TestPlatformUserAccessResource_RevokeOnDestroyFalse(t *testing.T) {
	t.Parallel()

	const userID = "11111111-1111-1111-1111-111111111111"
	store := newMockPlatformUserStore()
	_, providerCfg := mockPlatformServer(t, store.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_platform_user_access" "keep_on_destroy" {
  user_id           = "11111111-1111-1111-1111-111111111111"
  staff_roles       = ["support-agent"]
  staff_tenant_ids  = ["aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"]
  revoke_on_destroy = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_platform_user_access.keep_on_destroy", "revoke_on_destroy", "false"),
					resource.TestCheckResourceAttr("optimi_platform_user_access.keep_on_destroy", "access_version", "4"),
				),
			},
		},
	})

	store.mu.Lock()
	defer store.mu.Unlock()

	if len(store.patchCalls) != 1 {
		t.Fatalf("patchCalls = %d, want 1 (create only; destroy must skip PATCH when revoke_on_destroy = false)", len(store.patchCalls))
	}
	finalUser := store.users[userID]
	if !reflect.DeepEqual(finalUser.StaffRoles, []string{"support-agent"}) {
		t.Errorf("expected StaffRoles to remain intact when revoke_on_destroy = false, got %v", finalUser.StaffRoles)
	}
	if ids := staffTenantIDsFromMemberships(finalUser.Memberships); !reflect.DeepEqual(ids, []string{"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"}) {
		t.Errorf("expected staff tenant assignments to remain intact, got %v", ids)
	}
}

func TestPlatformUserAccessResource_Drift404RemovesFromState(t *testing.T) {
	t.Parallel()

	const userID = "11111111-1111-1111-1111-111111111111"
	store := newMockPlatformUserStore()
	_, providerCfg := mockPlatformServer(t, store.handler())

	cfg := providerCfg + `
resource "optimi_platform_user_access" "drift" {
  user_id     = "11111111-1111-1111-1111-111111111111"
  staff_roles = ["support-agent"]
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.TestCheckResourceAttr(
					"optimi_platform_user_access.drift",
					"access_version",
					"4",
				),
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					delete(store.users, userID)
					store.mu.Unlock()
				},
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestPlatformUserAccessResource_ErrorDiagnostics(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		config      string
		injectErr   *mockPlatformUserErr
		expectError *regexp.Regexp
	}{
		{
			name: "staff_role_required_from_server",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id          = "11111111-1111-1111-1111-111111111111"
  staff_roles      = []
  staff_tenant_ids = ["aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"]
}
`,
			expectError: regexp.MustCompile(`(?s)HTTP 400 \(staff_role_required\): staff tenant\s+assignments need at least one staff role`),
		},
		{
			name: "staff_membership_conflict_from_server",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id          = "11111111-1111-1111-1111-111111111111"
  staff_roles      = ["support-agent"]
  staff_tenant_ids = ["44444444-4444-4444-4444-444444444444"]
}
`,
			expectError: regexp.MustCompile(`(?s)HTTP 409 \(staff_membership_conflict\): the person\s+already has a customer membership in a requested tenant`),
		},
		{
			name: "version_conflict",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id     = "11111111-1111-1111-1111-111111111111"
  staff_roles = ["support-agent"]
}
`,
			injectErr: &mockPlatformUserErr{
				status: http.StatusConflict,
				code:   "version_conflict",
				detail: "this person's access changed since you opened it; reload and try again",
			},
			expectError: regexp.MustCompile(`(?s)HTTP 409 \(version_conflict\):.*Refresh state and\s+retry`),
		},
		{
			name: "last_platform_admin",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id     = "22222222-2222-2222-2222-222222222222"
  staff_roles = []
}
`,
			injectErr: &mockPlatformUserErr{
				status: http.StatusConflict,
				code:   "last_platform_admin",
				detail: "the platform must keep at least one active platform administrator who has signed in",
			},
			expectError: regexp.MustCompile(`(?s)HTTP 409 \(last_platform_admin\): the platform\s+must keep at least one active platform administrator`),
		},
		{
			name: "last_admin",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id     = "11111111-1111-1111-1111-111111111111"
  active      = false
  staff_roles = []
}
`,
			injectErr: &mockPlatformUserErr{
				status: http.StatusConflict,
				code:   "last_admin",
				detail: "this person is the only active administrator of: Acme Corp",
			},
			expectError: regexp.MustCompile(`(?s)HTTP 409 \(last_admin\): this person is the only\s+active administrator of: Acme Corp`),
		},
		{
			name: "cannot_suspend_self",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id     = "22222222-2222-2222-2222-222222222222"
  active      = false
  staff_roles = ["platform-admin"]
}
`,
			injectErr: &mockPlatformUserErr{
				status: http.StatusBadRequest,
				code:   "cannot_suspend_self",
				detail: "you cannot suspend your own account",
			},
			expectError: regexp.MustCompile(`(?s)HTTP 400 \(cannot_suspend_self\): you cannot\s+suspend your own account`),
		},
		{
			name: "invalid_email",
			config: `
resource "optimi_platform_user_access" "test" {
  user_id     = "11111111-1111-1111-1111-111111111111"
  staff_roles = ["support-agent"]
}
`,
			injectErr: &mockPlatformUserErr{
				status: http.StatusBadRequest,
				code:   "invalid_email",
				detail: "staff roles need an address on the staff domain",
			},
			expectError: regexp.MustCompile(`(?s)HTTP 400 \(invalid_email\): staff roles need an\s+address on the staff domain`),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := newMockPlatformUserStore()
			store.nextPatchErr = tc.injectErr
			_, providerCfg := mockPlatformServer(t, store.handler())

			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
				Steps: []resource.TestStep{
					{
						Config:      providerCfg + tc.config,
						ExpectError: tc.expectError,
					},
				},
			})
		})
	}
}
