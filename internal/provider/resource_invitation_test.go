package provider

import (
	"encoding/json"
	"fmt"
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

type mockInvitationStore struct {
	mu       sync.Mutex
	order    []string
	items    map[string]platformapi.Invitation
	nextID   int
	now      time.Time
	pageSize int

	sawMissingTenantHeader bool
	tenantHeadersSeen      []string
	idempotencyKeys        []string
	listPagesServed        int
	listStatusFilters      []string
	editBodies             []platformapi.EditInvitationRequest
	revokeCalls            int

	nextEditErr   *mockProblem
	nextRevokeErr *mockProblem
}

func newMockInvitationStore(pageSize int) *mockInvitationStore {
	return &mockInvitationStore{
		items:    make(map[string]platformapi.Invitation),
		now:      time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC),
		pageSize: pageSize,
	}
}

func (s *mockInvitationStore) seed(inv platformapi.Invitation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.order = append(s.order, inv.Id)
	s.items[inv.Id] = inv
}

func (s *mockInvitationStore) handler() http.Handler {
	mux := http.NewServeMux()

	requireTenant := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return "", false
		}
		tenantID := r.Header.Get(client.TenantHeader)
		if tenantID == "" {
			s.mu.Lock()
			s.sawMissingTenantHeader = true
			s.mu.Unlock()
			writeProblem(w, http.StatusForbidden, "tenant_access_denied", "X-Optimi-Tenant is required")
			return "", false
		}
		s.mu.Lock()
		s.tenantHeadersSeen = append(s.tenantHeadersSeen, tenantID)
		s.mu.Unlock()
		return tenantID, true
	}

	mux.HandleFunc("GET /v1/invitations", func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := requireTenant(w, r)
		if !ok {
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		statusFilter := r.URL.Query().Get("status")
		s.listStatusFilters = append(s.listStatusFilters, statusFilter)
		s.listPagesServed++

		var filtered []platformapi.Invitation
		for _, id := range s.order {
			inv, exists := s.items[id]
			if !exists || inv.TenantId != tenantID {
				continue
			}
			if statusFilter != "" && string(inv.Status) != statusFilter {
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

		page := platformapi.InvitationPage{
			Items: filtered[offset:end],
		}
		if page.Items == nil {
			page.Items = []platformapi.Invitation{}
		}
		if end < len(filtered) {
			next := strconv.Itoa(end)
			page.NextCursor = &next
		}
		writeJSON(w, http.StatusOK, page)
	})

	mux.HandleFunc("POST /v1/invitations", func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := requireTenant(w, r)
		if !ok {
			return
		}

		idempKey := r.Header.Get(client.IdempotencyKeyHeader)
		if idempKey == "" {
			writeProblem(w, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key header is required")
			return
		}

		var body platformapi.CreateInvitationRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.idempotencyKeys = append(s.idempotencyKeys, idempKey)
		s.nextID++
		id := fmt.Sprintf("22222222-2222-2222-2222-%012d", s.nextID)

		var roles []string
		if body.Roles != nil {
			roles = slices.Clone(*body.Roles)
			slices.Sort(roles)
		}

		createdAt := s.now
		s.now = s.now.Add(time.Minute)

		inv := platformapi.Invitation{
			Id:         id,
			TenantId:   tenantID,
			Email:      body.Email,
			Roles:      roles,
			Generation: 1,
			Status:     platformapi.InvitationStatusPending,
			Delivery:   platformapi.InvitationDelivery{Status: platformapi.InvitationDeliveryStatusPending},
			InvitedBy:  "Test Admin",
			CreatedAt:  createdAt,
			IssuedAt:   createdAt,
			ExpiresAt:  createdAt.Add(7 * 24 * time.Hour),
		}
		s.order = append(s.order, id)
		s.items[id] = inv
		writeJSON(w, http.StatusCreated, inv)
	})

	mux.HandleFunc("PATCH /v1/invitations/{invitationId}", func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := requireTenant(w, r)
		if !ok {
			return
		}

		id := r.PathValue("invitationId")
		var body platformapi.EditInvitationRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.editBodies = append(s.editBodies, body)

		if s.nextEditErr != nil {
			err := s.nextEditErr
			s.nextEditErr = nil
			writeProblem(w, err.status, err.code, err.detail)
			return
		}

		inv, exists := s.items[id]
		if !exists || inv.TenantId != tenantID {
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
		if body.Email == nil && body.Roles == nil {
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
		inv.Generation++
		inv.Status = platformapi.InvitationStatusPending
		inv.IssuedAt = s.now
		inv.ExpiresAt = s.now.Add(7 * 24 * time.Hour)
		s.now = s.now.Add(time.Minute)

		s.items[id] = inv
		writeJSON(w, http.StatusOK, inv)
	})

	mux.HandleFunc("POST /v1/invitations/{invitationId}/revoke", func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := requireTenant(w, r)
		if !ok {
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
		if !exists || inv.TenantId != tenantID {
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

func TestInvitationResourceLifecyclePaginationAndImport(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"
	const providerDefaultTenant = "99999999-9999-9999-9999-999999999999"

	store := newMockInvitationStore(2)
	// Seed 3 earlier invitations so our created invitation lands on page 2+.
	seedTime := time.Date(2026, 4, 30, 8, 0, 0, 0, time.UTC)
	for i := 1; i <= 3; i++ {
		store.seed(platformapi.Invitation{
			Id:         fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
			TenantId:   tenantID,
			Email:      openapi_types.Email(fmt.Sprintf("seed%d@example.com", i)),
			Roles:      []string{"customer-viewer"},
			Generation: 1,
			Status:     platformapi.InvitationStatusPending,
			Delivery:   platformapi.InvitationDelivery{Status: platformapi.InvitationDeliveryStatusAccepted},
			InvitedBy:  "Seeder",
			CreatedAt:  seedTime,
			IssuedAt:   seedTime,
			ExpiresAt:  seedTime.Add(7 * 24 * time.Hour),
		})
	}

	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), providerDefaultTenant)

	var invitationID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			store.mu.Lock()
			defer store.mu.Unlock()

			if store.sawMissingTenantHeader {
				return fmt.Errorf("expected X-Optimi-Tenant header on every tenant invitation request")
			}
			for _, hdr := range store.tenantHeadersSeen {
				if hdr != tenantID {
					return fmt.Errorf("X-Optimi-Tenant = %q, want resource tenant_id %q", hdr, tenantID)
				}
			}
			if len(store.idempotencyKeys) != 1 || store.idempotencyKeys[0] == "" {
				return fmt.Errorf("expected 1 non-empty Idempotency-Key on Create, got %v", store.idempotencyKeys)
			}
			if store.listPagesServed < 2 {
				return fmt.Errorf("expected paginated list reads (>= 2 pages), got %d", store.listPagesServed)
			}
			for _, filter := range store.listStatusFilters {
				if filter != "" {
					return fmt.Errorf("expected unfiltered list status query param, got %q", filter)
				}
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
resource "optimi_invitation" "analyst" {
  tenant_id = %q
  email     = "analyst@example.com"
  roles     = ["customer-viewer"]
}
`, tenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_invitation.analyst", "id"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "email", "analyst@example.com"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "roles.#", "1"),
					resource.TestCheckTypeSetElemAttr("optimi_invitation.analyst", "roles.*", "customer-viewer"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "generation", "1"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "status", "pending"),
					resource.TestCheckNoResourceAttr("optimi_invitation.analyst", "member_id"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "created_at", "2026-05-01T09:00:00Z"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "expires_at", "2026-05-08T09:00:00Z"),
					func(s *terraform.State) error {
						rs := s.RootModule().Resources["optimi_invitation.analyst"]
						invitationID = rs.Primary.ID
						return nil
					},
				),
			},
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_invitation" "analyst" {
  tenant_id = %q
  email     = "senior-analyst@example.com"
  roles     = ["customer-admin", "customer-viewer"]
}
`, tenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("optimi_invitation.analyst", "id", &invitationID),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "email", "senior-analyst@example.com"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_invitation.analyst", "roles.*", "customer-admin"),
					resource.TestCheckTypeSetElemAttr("optimi_invitation.analyst", "roles.*", "customer-viewer"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "generation", "2"),
					resource.TestCheckResourceAttr("optimi_invitation.analyst", "status", "pending"),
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
				ResourceName:      "optimi_invitation.analyst",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					rs := s.RootModule().Resources["optimi_invitation.analyst"]
					return formatCompositeID(tenantID, rs.Primary.ID), nil
				},
			},
		},
	})
}

func TestInvitationResourceDriftRevokedAndMissing(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"
	store := newMockInvitationStore(10)
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), tenantID)

	config := providerCfg + `
resource "optimi_invitation" "member" {
  email = "drift@example.com"
  roles = ["customer-viewer"]
}
`

	var firstID, secondID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_invitation.member", "tenant_id", tenantID),
					func(s *terraform.State) error {
						firstID = s.RootModule().Resources["optimi_invitation.member"].Primary.ID
						return nil
					},
				),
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
				Check: func(s *terraform.State) error {
					secondID = s.RootModule().Resources["optimi_invitation.member"].Primary.ID
					if secondID == firstID {
						return fmt.Errorf("expected recreation after external revoke, still got id %q", secondID)
					}
					return nil
				},
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					delete(store.items, secondID)
				},
				Config:             config,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

func TestInvitationResourceAcceptedPreservedAndDeleteIgnoresClosedAndGone(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"
	const memberID = "33333333-3333-3333-3333-333333333333"
	store := newMockInvitationStore(10)
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), tenantID)

	config := providerCfg + `
resource "optimi_invitation" "accepted" {
  email = "accepted@example.com"
  roles = ["customer-viewer"]
}
`

	var invitationID string
	acceptedAt := time.Date(2026, 5, 2, 12, 30, 0, 0, time.UTC)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: func(s *terraform.State) error {
					invitationID = s.RootModule().Resources["optimi_invitation.accepted"].Primary.ID
					return nil
				},
			},
			{
				PreConfig: func() {
					store.mu.Lock()
					defer store.mu.Unlock()
					inv := store.items[invitationID]
					mid := memberID
					inv.Status = platformapi.InvitationStatusAccepted
					inv.MemberId = &mid
					inv.AcceptedAt = &acceptedAt
					store.items[invitationID] = inv
				},
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("optimi_invitation.accepted", "id", &invitationID),
					resource.TestCheckResourceAttr("optimi_invitation.accepted", "status", "accepted"),
					resource.TestCheckResourceAttr("optimi_invitation.accepted", "member_id", memberID),
					resource.TestCheckResourceAttr("optimi_invitation.accepted", "accepted_at", "2026-05-02T12:30:00Z"),
					resource.TestCheckResourceAttr("optimi_invitation.accepted", "email", "accepted@example.com"),
					resource.TestCheckResourceAttr("optimi_invitation.accepted", "roles.#", "1"),
				),
			},
		},
	})
}

func TestInvitationResourceDeleteIgnores410Gone(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"
	store := newMockInvitationStore(10)
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_invitation" "gone" {
  email = "gone@example.com"
  roles = ["customer-viewer"]
}
`,
				Check: func(_ *terraform.State) error {
					store.mu.Lock()
					defer store.mu.Unlock()
					store.nextRevokeErr = &mockProblem{
						status: http.StatusGone,
						code:   "invitation_expired",
						detail: "this invitation has expired",
					}
					return nil
				},
			},
		},
	})
}

func TestInvitationResourceConflictDiagnostics(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"
	store := newMockInvitationStore(10)
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_invitation" "conflict" {
  email = "conflict@example.com"
  roles = ["customer-viewer"]
}
`,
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
				Config: providerCfg + `
resource "optimi_invitation" "conflict" {
  email = "conflict@example.com"
  roles = ["customer-admin"]
}
`,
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
				Config: providerCfg + `
resource "optimi_invitation" "conflict" {
  email = "conflict@example.com"
  roles = ["customer-admin"]
}
`,
				ExpectError: regexp.MustCompile(`invitation_closed`),
			},
		},
	})
}

func TestInvitationResourceValidationAndImportErrors(t *testing.T) {
	t.Parallel()

	store := newMockInvitationStore(10)
	_, providerCfgNoTenant := mockPlatformServer(t, store.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfgNoTenant + `
resource "optimi_invitation" "empty_roles" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  email     = "empty@example.com"
  roles     = []
}
`,
				ExpectError: regexp.MustCompile(`at least 1 element`),
			},
			{
				Config: providerCfgNoTenant + `
resource "optimi_invitation" "no_tenant" {
  email = "missing-tenant@example.com"
  roles = ["customer-viewer"]
}
`,
				ExpectError: regexp.MustCompile(`Missing Tenant ID`),
			},
			{
				Config: providerCfgNoTenant + `
resource "optimi_invitation" "valid" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  email     = "valid@example.com"
  roles     = ["customer-viewer"]
}
`,
			},
			{
				ResourceName:  "optimi_invitation.valid",
				ImportState:   true,
				ImportStateId: "missing-slash-id",
				ExpectError:   regexp.MustCompile(`Invalid Import ID`),
			},
		},
	})
}
