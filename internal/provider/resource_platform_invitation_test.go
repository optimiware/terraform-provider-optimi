package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type mockPlatformInvitationStore struct {
	mu           sync.Mutex
	operatorOrgs map[string]bool
	order        []string
	items        map[string]platformapi.PlatformInvitation
	nextID       int
	now          time.Time
	pageSize     int

	sawTenantHeader bool
	idempotencyKeys []string
	listPagesServed int
	createBodies    []platformapi.CreatePlatformInvitationRequest
	editBodies      []platformapi.EditPlatformInvitationRequest
	editRawJSON     []map[string]any
	revokeCalls     int

	nextEditErr   *mockProblem
	nextRevokeErr *mockProblem
}

func newMockPlatformInvitationStore(pageSize int, operatorOrgIDs ...string) *mockPlatformInvitationStore {
	ops := make(map[string]bool, len(operatorOrgIDs))
	for _, id := range operatorOrgIDs {
		ops[id] = true
	}
	return &mockPlatformInvitationStore{
		operatorOrgs: ops,
		items:        make(map[string]platformapi.PlatformInvitation),
		now:          time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC),
		pageSize:     pageSize,
	}
}

func (s *mockPlatformInvitationStore) seed(inv platformapi.PlatformInvitation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.order = append(s.order, inv.Id)
	s.items[inv.Id] = inv
}

func (s *mockPlatformInvitationStore) handler() http.Handler {
	mux := http.NewServeMux()

	checkPlatformHeaders := func(w http.ResponseWriter, r *http.Request) bool {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return false
		}
		if len(r.Header.Values(client.TenantHeader)) > 0 {
			s.mu.Lock()
			s.sawTenantHeader = true
			s.mu.Unlock()
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "platform invitation routes take no X-Optimi-Tenant header")
			return false
		}
		return true
	}

	mux.HandleFunc("GET /v1/platform/invitations", func(w http.ResponseWriter, r *http.Request) {
		if !checkPlatformHeaders(w, r) {
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.listPagesServed++

		var filtered []platformapi.PlatformInvitation
		for _, id := range s.order {
			inv, exists := s.items[id]
			if !exists {
				continue
			}
			filtered = append(filtered, inv)
		}

		offset := 0
		if rawCursor := r.URL.Query().Get("cursor"); rawCursor != "" {
			parsed, err := strconv.Atoi(rawCursor)
			if err != nil || parsed < 0 || parsed > len(filtered) {
				writeProblem(w, http.StatusBadRequest, "invalid_request", "invalid cursor")
				return
			}
			offset = parsed
		}

		pageSize := s.pageSize
		if pageSize <= 0 {
			pageSize = 100
		}
		end := offset + pageSize
		if end > len(filtered) {
			end = len(filtered)
		}

		page := platformapi.PlatformInvitationPage{
			Items: filtered[offset:end],
		}
		if page.Items == nil {
			page.Items = []platformapi.PlatformInvitation{}
		}
		if end < len(filtered) {
			next := strconv.Itoa(end)
			page.NextCursor = &next
		}
		writeJSON(w, http.StatusOK, page)
	})

	mux.HandleFunc("POST /v1/platform/invitations", func(w http.ResponseWriter, r *http.Request) {
		if !checkPlatformHeaders(w, r) {
			return
		}

		idempKey := r.Header.Get(client.IdempotencyKeyHeader)
		if idempKey == "" {
			writeProblem(w, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key header is required")
			return
		}

		var body platformapi.CreatePlatformInvitationRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.idempotencyKeys = append(s.idempotencyKeys, idempKey)
		s.createBodies = append(s.createBodies, body)
		s.nextID++
		id := fmt.Sprintf("44444444-4444-4444-4444-%012d", s.nextID)

		kind := platformapi.InvitationKindTenant
		if s.operatorOrgs[body.TenantId] {
			kind = platformapi.InvitationKindStaff
		}

		var roles []string
		if body.Roles != nil {
			roles = slices.Clone(*body.Roles)
			slices.Sort(roles)
		}
		staffTenantIDs := []string{}
		if body.StaffTenantIds != nil {
			staffTenantIDs = slices.Clone(*body.StaffTenantIds)
			slices.Sort(staffTenantIDs)
		}
		if kind == platformapi.InvitationKindTenant && len(staffTenantIDs) > 0 {
			writeProblem(w, http.StatusBadRequest, "invalid_request", "a tenant invitation cannot carry staff tenants")
			return
		}

		createdAt := s.now
		s.now = s.now.Add(time.Minute)

		inv := platformapi.PlatformInvitation{
			Id:             id,
			Kind:           kind,
			TenantId:       body.TenantId,
			Email:          body.Email,
			Roles:          roles,
			StaffTenantIds: staffTenantIDs,
			StaffTenants:   []platformapi.InvitationStaffTenant{},
			Generation:     1,
			Status:         platformapi.InvitationStatusPending,
			Delivery:       platformapi.InvitationDelivery{Status: platformapi.InvitationDeliveryStatusPending},
			InvitedBy:      "Platform Admin",
			CreatedAt:      createdAt,
			IssuedAt:       createdAt,
			ExpiresAt:      createdAt.Add(7 * 24 * time.Hour),
		}
		s.order = append(s.order, id)
		s.items[id] = inv
		writeJSON(w, http.StatusCreated, inv)
	})

	mux.HandleFunc("PATCH /v1/platform/invitations/{invitationId}", func(w http.ResponseWriter, r *http.Request) {
		if !checkPlatformHeaders(w, r) {
			return
		}

		id := r.PathValue("invitationId")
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
		var body platformapi.EditPlatformInvitationRequest
		if err := json.Unmarshal(rawBytes, &body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.editRawJSON = append(s.editRawJSON, rawMap)
		s.editBodies = append(s.editBodies, body)

		if s.nextEditErr != nil {
			err := s.nextEditErr
			s.nextEditErr = nil
			writeProblem(w, err.status, err.code, err.detail)
			return
		}

		inv, exists := s.items[id]
		if !exists {
			writeProblem(w, http.StatusNotFound, "invitation_not_found", "invitation not found")
			return
		}
		if inv.Status == platformapi.InvitationStatusAccepted || inv.Status == platformapi.InvitationStatusRevoked {
			writeProblem(w, http.StatusConflict, "invitation_closed", "this invitation is accepted or revoked")
			return
		}
		if body.ExpectedGeneration != inv.Generation {
			writeProblem(w, http.StatusConflict, "stale_invitation", "this invitation changed since you opened it; reload and try again")
			return
		}
		if body.Email == nil && body.Roles == nil && body.StaffTenantIds == nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", "nothing to change")
			return
		}

		if body.Email != nil {
			inv.Email = *body.Email
		}
		if body.Roles != nil {
			roles := slices.Clone(*body.Roles)
			slices.Sort(roles)
			inv.Roles = roles
		}
		if body.StaffTenantIds != nil {
			ids := slices.Clone(*body.StaffTenantIds)
			slices.Sort(ids)
			inv.StaffTenantIds = ids
		}
		inv.Generation++
		inv.Status = platformapi.InvitationStatusPending
		inv.IssuedAt = s.now
		inv.ExpiresAt = s.now.Add(7 * 24 * time.Hour)
		s.now = s.now.Add(time.Minute)

		s.items[id] = inv
		writeJSON(w, http.StatusOK, inv)
	})

	mux.HandleFunc("POST /v1/platform/invitations/{invitationId}/revoke", func(w http.ResponseWriter, r *http.Request) {
		if !checkPlatformHeaders(w, r) {
			return
		}

		id := r.PathValue("invitationId")

		s.mu.Lock()
		defer s.mu.Unlock()

		s.revokeCalls++

		if s.nextRevokeErr != nil {
			err := s.nextRevokeErr
			s.nextRevokeErr = nil
			writeProblem(w, err.status, err.code, err.detail)
			return
		}

		inv, exists := s.items[id]
		if !exists {
			writeProblem(w, http.StatusNotFound, "invitation_not_found", "invitation not found")
			return
		}
		if inv.Status == platformapi.InvitationStatusAccepted {
			writeProblem(w, http.StatusConflict, "invitation_closed", "this invitation is accepted or revoked")
			return
		}
		revokedAt := s.now
		s.now = s.now.Add(time.Minute)
		inv.Status = platformapi.InvitationStatusRevoked
		inv.RevokedAt = &revokedAt
		s.items[id] = inv
		writeJSON(w, http.StatusOK, inv)
	})

	return mux
}

func TestPlatformInvitationResourceStaffLifecyclePaginationAndImport(t *testing.T) {
	t.Parallel()

	const operatorOrgID = "00000000-0000-0000-0000-000000000001"
	const customerTenant1 = "11111111-1111-1111-1111-111111111111"
	const customerTenant2 = "22222222-2222-2222-2222-222222222222"
	const customerTenant3 = "33333333-3333-3333-3333-333333333333"
	const providerDefaultTenant = "99999999-9999-9999-9999-999999999999"

	store := newMockPlatformInvitationStore(2, operatorOrgID)
	// Seed 3 invitations so Read must paginate across multiple pages.
	seedTime := time.Date(2026, 4, 30, 8, 0, 0, 0, time.UTC)
	for i := 1; i <= 3; i++ {
		store.seed(platformapi.PlatformInvitation{
			Id:             fmt.Sprintf("aaaaaaaa-aaaa-aaaa-aaaa-%012d", i),
			Kind:           platformapi.InvitationKindTenant,
			TenantId:       customerTenant1,
			Email:          openapi_types.Email(fmt.Sprintf("seed%d@customer.example", i)),
			Roles:          []string{"customer-viewer"},
			StaffTenantIds: []string{},
			StaffTenants:   []platformapi.InvitationStaffTenant{},
			Generation:     1,
			Status:         platformapi.InvitationStatusPending,
			Delivery:       platformapi.InvitationDelivery{Status: platformapi.InvitationDeliveryStatusAccepted},
			InvitedBy:      "Seeder",
			CreatedAt:      seedTime,
			IssuedAt:       seedTime,
			ExpiresAt:      seedTime.Add(7 * 24 * time.Hour),
		})
	}

	// Configure a provider-level default tenant_id to prove X-Optimi-Tenant is NEVER sent.
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), providerDefaultTenant)

	var invitationID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			store.mu.Lock()
			defer store.mu.Unlock()

			if store.sawTenantHeader {
				return fmt.Errorf("unexpected X-Optimi-Tenant header sent on installation-wide platform invitation route")
			}
			if len(store.idempotencyKeys) != 1 || store.idempotencyKeys[0] == "" {
				return fmt.Errorf("expected 1 non-empty Idempotency-Key on Create, got %v", store.idempotencyKeys)
			}
			if store.listPagesServed < 2 {
				return fmt.Errorf("expected paginated list reads (>= 2 pages), got %d", store.listPagesServed)
			}
			if store.revokeCalls != 1 {
				return fmt.Errorf("revokeCalls = %d, want 1", store.revokeCalls)
			}
			inv, ok := store.items[invitationID]
			if !ok {
				return fmt.Errorf("expected invitation %q to remain as history in store", invitationID)
			}
			if inv.Status != platformapi.InvitationStatusRevoked {
				return fmt.Errorf("invitation status after destroy = %q, want revoked", inv.Status)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "sre" {
  tenant_id        = %q
  email            = "sre@optimi.example"
  roles            = ["platform-admin"]
  staff_tenant_ids = [%q, %q]
}
`, operatorOrgID, customerTenant1, customerTenant2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_platform_invitation.sre", "id"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "tenant_id", operatorOrgID),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "email", "sre@optimi.example"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "kind", "staff"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "roles.#", "1"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "roles.*", "platform-admin"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "staff_tenant_ids.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "staff_tenant_ids.*", customerTenant1),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "staff_tenant_ids.*", customerTenant2),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "generation", "1"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "status", "pending"),
					resource.TestCheckNoResourceAttr("optimi_platform_invitation.sre", "member_id"),
					resource.TestCheckNoResourceAttr("optimi_platform_invitation.sre", "user_id"),
					func(s *terraform.State) error {
						invitationID = s.RootModule().Resources["optimi_platform_invitation.sre"].Primary.ID
						return nil
					},
				),
			},
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "sre" {
  tenant_id        = %q
  email            = "lead-sre@optimi.example"
  roles            = ["platform-admin", "support-engineer"]
  staff_tenant_ids = [%q, %q]
}
`, operatorOrgID, customerTenant2, customerTenant3),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("optimi_platform_invitation.sre", "id", &invitationID),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "email", "lead-sre@optimi.example"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "kind", "staff"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "roles.*", "platform-admin"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "roles.*", "support-engineer"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "staff_tenant_ids.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "staff_tenant_ids.*", customerTenant2),
					resource.TestCheckTypeSetElemAttr("optimi_platform_invitation.sre", "staff_tenant_ids.*", customerTenant3),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "generation", "2"),
					func(_ *terraform.State) error {
						store.mu.Lock()
						defer store.mu.Unlock()
						if len(store.editBodies) != 1 {
							return fmt.Errorf("editBodies = %d, want 1", len(store.editBodies))
						}
						if store.editBodies[0].ExpectedGeneration != 1 {
							return fmt.Errorf("expectedGeneration = %d, want 1", store.editBodies[0].ExpectedGeneration)
						}
						return nil
					},
				),
			},
			{
				// Clearing staff_tenant_ids by omitting it must send an explicit empty array in PATCH
				// and return null in Terraform state cleanly.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "sre" {
  tenant_id = %q
  email     = "lead-sre@optimi.example"
  roles     = ["platform-admin", "support-engineer"]
}
`, operatorOrgID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("optimi_platform_invitation.sre", "id", &invitationID),
					resource.TestCheckNoResourceAttr("optimi_platform_invitation.sre", "staff_tenant_ids"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.sre", "generation", "3"),
					func(_ *terraform.State) error {
						store.mu.Lock()
						defer store.mu.Unlock()
						if len(store.editRawJSON) != 2 {
							return fmt.Errorf("editRawJSON = %d, want 2", len(store.editRawJSON))
						}
						raw, hasKey := store.editRawJSON[1]["staffTenantIds"]
						if !hasKey {
							return fmt.Errorf("expected explicit staffTenantIds key in PATCH when clearing staff_tenant_ids")
						}
						arr, ok := raw.([]any)
						if !ok || len(arr) != 0 {
							return fmt.Errorf("expected empty staffTenantIds array, got %#v", raw)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "optimi_platform_invitation.sre",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestPlatformInvitationResourceCustomerAcceptedAndDeleteIgnoresClosed(t *testing.T) {
	t.Parallel()

	const customerOrgID = "11111111-1111-1111-1111-111111111111"
	const memberID = "55555555-5555-5555-5555-555555555555"
	const userID = "66666666-6666-6666-6666-666666666666"

	store := newMockPlatformInvitationStore(10)
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), "99999999-9999-9999-9999-999999999999")

	config := providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "customer" {
  tenant_id = %q
  email     = "owner@customer.example"
  roles     = ["customer-admin"]
}
`, customerOrgID)

	var invitationID string
	acceptedAt := time.Date(2026, 5, 3, 14, 0, 0, 0, time.UTC)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			store.mu.Lock()
			defer store.mu.Unlock()
			if store.sawTenantHeader {
				return fmt.Errorf("unexpected X-Optimi-Tenant header on platform invitation route")
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_platform_invitation.customer", "kind", "tenant"),
					resource.TestCheckNoResourceAttr("optimi_platform_invitation.customer", "staff_tenant_ids"),
					func(s *terraform.State) error {
						invitationID = s.RootModule().Resources["optimi_platform_invitation.customer"].Primary.ID
						return nil
					},
				),
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					inv := store.items[invitationID]
					mid := memberID
					uid := userID
					inv.Status = platformapi.InvitationStatusAccepted
					inv.MemberId = &mid
					inv.UserId = &uid
					inv.AcceptedAt = &acceptedAt
					store.items[invitationID] = inv
				},
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("optimi_platform_invitation.customer", "id", &invitationID),
					resource.TestCheckResourceAttr("optimi_platform_invitation.customer", "kind", "tenant"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.customer", "status", "accepted"),
					resource.TestCheckResourceAttr("optimi_platform_invitation.customer", "member_id", memberID),
					resource.TestCheckResourceAttr("optimi_platform_invitation.customer", "user_id", userID),
					resource.TestCheckResourceAttr("optimi_platform_invitation.customer", "accepted_at", "2026-05-03T14:00:00Z"),
				),
			},
		},
	})
}

func TestPlatformInvitationResourceDriftRevokedAndDeleteIgnores410(t *testing.T) {
	t.Parallel()

	const operatorOrgID = "00000000-0000-0000-0000-000000000001"
	store := newMockPlatformInvitationStore(10, operatorOrgID)
	_, providerCfg := mockPlatformServer(t, store.handler())

	config := providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "staff" {
  tenant_id = %q
  email     = "ops@optimi.example"
  roles     = ["platform-admin"]
}
`, operatorOrgID)

	var firstID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: func(s *terraform.State) error {
					firstID = s.RootModule().Resources["optimi_platform_invitation.staff"].Primary.ID
					return nil
				},
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					inv := store.items[firstID]
					now := store.now
					inv.Status = platformapi.InvitationStatusRevoked
					inv.RevokedAt = &now
					store.items[firstID] = inv
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: config,
				Check: func(_ *terraform.State) error {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.nextRevokeErr = &mockProblem{
						status: http.StatusGone,
						code:   "invitation_revoked",
						detail: "this invitation was revoked",
					}
					return nil
				},
			},
		},
	})
}

func TestPlatformInvitationResourceConflictDiagnostics(t *testing.T) {
	t.Parallel()

	const operatorOrgID = "00000000-0000-0000-0000-000000000001"
	store := newMockPlatformInvitationStore(10, operatorOrgID)
	_, providerCfg := mockPlatformServer(t, store.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "conflict" {
  tenant_id = %q
  email     = "conflict@optimi.example"
  roles     = ["platform-admin"]
}
`, operatorOrgID),
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.nextEditErr = &mockProblem{
						status: http.StatusConflict,
						code:   "stale_invitation",
						detail: "this invitation changed since you opened it; reload and try again",
					}
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "conflict" {
  tenant_id = %q
  email     = "conflict@optimi.example"
  roles     = ["support-engineer"]
}
`, operatorOrgID),
				ExpectError: regexp.MustCompile(`stale_invitation`),
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.nextEditErr = &mockProblem{
						status: http.StatusConflict,
						code:   "invitation_closed",
						detail: "this invitation is accepted or revoked",
					}
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_platform_invitation" "conflict" {
  tenant_id = %q
  email     = "conflict@optimi.example"
  roles     = ["support-engineer"]
}
`, operatorOrgID),
				ExpectError: regexp.MustCompile(`invitation_closed`),
			},
		},
	})
}
