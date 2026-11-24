package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type memberMockServer struct {
	mu                      sync.Mutex
	members                 map[string]platformapi.Member // key: tenantID + "/" + memberID
	getCalls                int
	patchCalls              int
	deleteCalls             int
	lastPatchBody           platformapi.PatchMemberRequest
	lastPatchRaw            map[string]any
	missingTenantHeader     bool
	missingIdempotencyKey   bool
	failNextPatchLastAdmin  bool
	failNextPatchNotGrant   bool
	failNextDeleteLastAdmin bool
	failNextDeleteNotFound  bool
}

func newMemberMockServer() *memberMockServer {
	return &memberMockServer{
		members: make(map[string]platformapi.Member),
	}
}

func (m *memberMockServer) seed(tenantID string, member platformapi.Member) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.members[tenantID+"/"+member.Id] = member
}

func (m *memberMockServer) remove(tenantID, memberID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.members, tenantID+"/"+memberID)
}

func (m *memberMockServer) get(tenantID, memberID string) (platformapi.Member, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.members[tenantID+"/"+memberID]
	return v, ok
}

func (m *memberMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/members/{memberId}", m.handleGet)
	mux.HandleFunc("PATCH /v1/members/{memberId}", m.handlePatch)
	mux.HandleFunc("DELETE /v1/members/{memberId}", m.handleDelete)
	return mux
}

func (m *memberMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
	if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
		writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return "", false
	}
	tenant := r.Header.Get(client.TenantHeader)
	if tenant == "" {
		m.missingTenantHeader = true
		writeProblem(w, http.StatusForbidden, "tenant_access_denied", "X-Optimi-Tenant is required")
		return "", false
	}
	if requireIdempotency && r.Header.Get(client.IdempotencyKeyHeader) == "" {
		m.missingIdempotencyKey = true
		writeProblem(w, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header is required")
		return "", false
	}
	return tenant, true
}

func (m *memberMockServer) handleGet(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, false)
	if !ok {
		return
	}

	m.getCalls++
	memberID := r.PathValue("memberId")
	member, exists := m.members[tenant+"/"+memberID]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	writeJSON(w, http.StatusOK, member)
}

func (m *memberMockServer) handlePatch(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}

	if m.failNextPatchLastAdmin {
		m.failNextPatchLastAdmin = false
		writeProblem(w, http.StatusConflict, "last_admin", "a tenant must keep at least one active administrator")
		return
	}
	if m.failNextPatchNotGrant {
		m.failNextPatchNotGrant = false
		writeProblem(w, http.StatusForbidden, "role_not_grantable", "caller cannot grant requested role")
		return
	}

	memberID := r.PathValue("memberId")
	key := tenant + "/" + memberID
	member, exists := m.members[key]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}

	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	encoded, _ := json.Marshal(raw)
	var body platformapi.PatchMemberRequest
	if err := json.Unmarshal(encoded, &body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	m.patchCalls++
	m.lastPatchBody = body
	m.lastPatchRaw = raw

	if body.DisplayName != nil {
		v := *body.DisplayName
		member.DisplayName = &v
	}
	if body.Active != nil {
		member.Active = *body.Active
	}
	if body.Roles != nil {
		member.Roles = slices.Clone(*body.Roles)
	}
	m.members[key] = member
	writeJSON(w, http.StatusOK, member)
}

func (m *memberMockServer) handleDelete(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}

	if m.failNextDeleteLastAdmin {
		m.failNextDeleteLastAdmin = false
		writeProblem(w, http.StatusConflict, "last_admin", "a tenant must keep at least one active administrator")
		return
	}
	if m.failNextDeleteNotFound {
		m.failNextDeleteNotFound = false
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}

	m.deleteCalls++
	memberID := r.PathValue("memberId")
	key := tenant + "/" + memberID
	if _, exists := m.members[key]; !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	delete(m.members, key)
	w.WriteHeader(http.StatusNoContent)
}

func testMemberFixture(id, userID, email, displayName string, active bool, roles []string) platformapi.Member {
	createdAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	origin := "invite"
	status := platformapi.MemberStatusActive
	overrides := 1
	return platformapi.Member{
		Id:               id,
		UserId:           userID,
		Email:            &email,
		DisplayName:      &displayName,
		Origin:           &origin,
		Roles:            slices.Clone(roles),
		Status:           &status,
		Active:           active,
		CreatedAt:        &createdAt,
		FeatureOverrides: &overrides,
	}
}

func TestMemberResourceUnmanagedRolesAndRemoveOnDestroyFalse(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "22222222-2222-2222-2222-222222222222"
		userID   = "33333333-3333-3333-3333-333333333333"
	)

	mock := newMemberMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "alice@example.com", "Alice Initial", true, []string{"customer-admin"}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				// Step 1: Adopt without display_name/active/roles -> GET only, no PATCH, roles stays null.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "alice" {
  member_id = %q
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member.alice", "id", tenantID+"/"+memberID),
					resource.TestCheckResourceAttr("optimi_member.alice", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_member.alice", "member_id", memberID),
					resource.TestCheckResourceAttr("optimi_member.alice", "display_name", "Alice Initial"),
					resource.TestCheckResourceAttr("optimi_member.alice", "active", "true"),
					resource.TestCheckNoResourceAttr("optimi_member.alice", "roles.#"),
					resource.TestCheckResourceAttr("optimi_member.alice", "remove_on_destroy", "false"),
					resource.TestCheckResourceAttr("optimi_member.alice", "user_id", userID),
					resource.TestCheckResourceAttr("optimi_member.alice", "email", "alice@example.com"),
					resource.TestCheckResourceAttr("optimi_member.alice", "origin", "invite"),
					resource.TestCheckResourceAttr("optimi_member.alice", "status", "active"),
					resource.TestCheckResourceAttr("optimi_member.alice", "created_at", "2026-03-01T12:00:00Z"),
					resource.TestCheckResourceAttr("optimi_member.alice", "feature_overrides", "1"),
					func(*terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 0 {
							return fmt.Errorf("expected 0 PATCH calls when adopting without mutations, got %d", mock.patchCalls)
						}
						return nil
					},
				),
			},
			{
				// Step 2: Update display_name only; roles must NOT be sent in PATCH and server roles stay intact.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "alice" {
  member_id    = %q
  display_name = "Alice Updated"
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member.alice", "display_name", "Alice Updated"),
					resource.TestCheckNoResourceAttr("optimi_member.alice", "roles.#"),
					func(*terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 1 {
							return fmt.Errorf("expected 1 PATCH call, got %d", mock.patchCalls)
						}
						if _, hasRoles := mock.lastPatchRaw["roles"]; hasRoles {
							return fmt.Errorf("PATCH must omit roles when unmanaged, got %v", mock.lastPatchRaw)
						}
						member := mock.members[tenantID+"/"+memberID]
						if !slices.Equal(member.Roles, []string{"customer-admin"}) {
							return fmt.Errorf("server roles = %v, want [customer-admin]", member.Roles)
						}
						return nil
					},
				),
			},
			{
				// Step 3: External role change (e.g. via optimi_member_role) must NOT cause drift when roles is omitted.
				PreConfig: func() {
					mock.mu.Lock()
					key := tenantID + "/" + memberID
					m := mock.members[key]
					m.Roles = []string{"customer-admin", "custom-ops"}
					mock.members[key] = m
					mock.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "alice" {
  member_id    = %q
  display_name = "Alice Updated"
}
`, memberID),
				PlanOnly: true,
			},
			{
				// Step 4: Import composite ID <tenant_id>/<member_id>.
				ResourceName:      "optimi_member.alice",
				ImportState:       true,
				ImportStateId:     tenantID + "/" + memberID,
				ImportStateVerify: true,
			},
		},
	})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.missingTenantHeader {
		t.Fatal("expected X-Optimi-Tenant on every request")
	}
	if mock.missingIdempotencyKey {
		t.Fatal("expected Idempotency-Key on every mutation")
	}
	if mock.deleteCalls != 0 {
		t.Fatalf("expected 0 DELETE calls when remove_on_destroy=false, got %d", mock.deleteCalls)
	}
	if _, exists := mock.members[tenantID+"/"+memberID]; !exists {
		t.Fatal("member should still exist on server when remove_on_destroy=false")
	}
}

func TestMemberResourceAuthoritativeRolesAndRemoveOnDestroyTrue(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "44444444-4444-4444-4444-444444444444"
		userID   = "55555555-5555-5555-5555-555555555555"
	)

	mock := newMemberMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "bob@example.com", "Bob Old", true, []string{"customer-viewer"}))

	_, providerCfg := mockPlatformServer(t, mock.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				// Step 1: Create with display_name, active, authoritative roles, remove_on_destroy = false.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "bob" {
  tenant_id         = %q
  member_id         = %q
  display_name      = "Bob Example"
  active            = true
  roles             = ["customer-admin", "custom-ops"]
  remove_on_destroy = false
}
`, tenantID, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member.bob", "display_name", "Bob Example"),
					resource.TestCheckResourceAttr("optimi_member.bob", "active", "true"),
					resource.TestCheckResourceAttr("optimi_member.bob", "roles.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_member.bob", "roles.*", "customer-admin"),
					resource.TestCheckTypeSetElemAttr("optimi_member.bob", "roles.*", "custom-ops"),
					resource.TestCheckResourceAttr("optimi_member.bob", "remove_on_destroy", "false"),
				),
			},
			{
				// Step 2: Change only remove_on_destroy -> must skip PATCH.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "bob" {
  tenant_id         = %q
  member_id         = %q
  display_name      = "Bob Example"
  active            = true
  roles             = ["customer-admin", "custom-ops"]
  remove_on_destroy = true
}
`, tenantID, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member.bob", "remove_on_destroy", "true"),
					func(*terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 1 {
							return fmt.Errorf("expected PATCH to be skipped when only remove_on_destroy changes, got %d calls", mock.patchCalls)
						}
						return nil
					},
				),
			},
			{
				// Step 3: Update active=false and roles=["customer-viewer"].
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "bob" {
  tenant_id         = %q
  member_id         = %q
  display_name      = "Bob Example"
  active            = false
  roles             = ["customer-viewer"]
  remove_on_destroy = true
}
`, tenantID, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member.bob", "active", "false"),
					resource.TestCheckResourceAttr("optimi_member.bob", "roles.#", "1"),
					resource.TestCheckTypeSetElemAttr("optimi_member.bob", "roles.*", "customer-viewer"),
				),
			},
			{
				// Step 4: Remove roles from HCL (stop managing roles) -> skips PATCH, preserves server roles.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "bob" {
  tenant_id         = %q
  member_id         = %q
  display_name      = "Bob Example"
  active            = false
  remove_on_destroy = true
}
`, tenantID, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr("optimi_member.bob", "roles.#"),
					func(*terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 2 {
							return fmt.Errorf("expected PATCH to be skipped when dropping roles management, got %d calls", mock.patchCalls)
						}
						member := mock.members[tenantID+"/"+memberID]
						if !slices.Equal(member.Roles, []string{"customer-viewer"}) {
							return fmt.Errorf("server roles = %v, want [customer-viewer]", member.Roles)
						}
						return nil
					},
				),
			},
		},
	})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.missingTenantHeader {
		t.Fatal("expected X-Optimi-Tenant on every request")
	}
	if mock.missingIdempotencyKey {
		t.Fatal("expected Idempotency-Key on every mutation")
	}
	if mock.deleteCalls != 1 {
		t.Fatalf("expected 1 DELETE call when remove_on_destroy=true, got %d", mock.deleteCalls)
	}
	if _, exists := mock.members[tenantID+"/"+memberID]; exists {
		t.Fatal("expected member to be deleted from server when remove_on_destroy=true")
	}
}

func TestMemberResourceDriftRemovalAndAPIErrors(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "66666666-6666-6666-6666-666666666666"
		userID   = "77777777-7777-7777-7777-777777777777"
	)

	mock := newMemberMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "carol@example.com", "Carol", true, []string{"customer-admin"}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "carol" {
  member_id         = %q
  display_name      = "Carol"
  active            = true
  roles             = ["customer-admin"]
  remove_on_destroy = false
}
`, memberID),
			},
			{
				// 409 last_admin on PATCH when deactivating last admin.
				PreConfig: func() {
					mock.mu.Lock()
					mock.failNextPatchLastAdmin = true
					mock.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "carol" {
  member_id         = %q
  display_name      = "Carol"
  active            = false
  roles             = ["customer-admin"]
  remove_on_destroy = false
}
`, memberID),
				ExpectError: regexp.MustCompile(`HTTP 409 \(last_admin\)`),
			},
			{
				// 403 role_not_grantable on PATCH when assigning an ungrantable role.
				PreConfig: func() {
					mock.mu.Lock()
					mock.failNextPatchNotGrant = true
					mock.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "carol" {
  member_id         = %q
  display_name      = "Carol"
  active            = true
  roles             = ["customer-admin", "super-role"]
  remove_on_destroy = false
}
`, memberID),
				ExpectError: regexp.MustCompile(`HTTP 403 \(role_not_grantable\)`),
			},
			{
				// 404 drift removal during Read causes non-empty plan to re-create.
				PreConfig: func() {
					mock.remove(tenantID, memberID)
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "carol" {
  member_id         = %q
  display_name      = "Carol"
  active            = true
  roles             = ["customer-admin"]
  remove_on_destroy = false
}
`, memberID),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Re-seed so final destroy succeeds cleanly.
				PreConfig: func() {
					mock.seed(tenantID, testMemberFixture(memberID, userID, "carol@example.com", "Carol", true, []string{"customer-admin"}))
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "carol" {
  member_id         = %q
  display_name      = "Carol"
  active            = true
  roles             = ["customer-admin"]
  remove_on_destroy = false
}
`, memberID),
			},
		},
	})
}

func TestMemberResourceDeleteLastAdminError(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "88888888-8888-8888-8888-888888888888"
		userID   = "99999999-9999-9999-9999-999999999999"
	)

	mock := newMemberMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "dave@example.com", "Dave", true, []string{"customer-admin"}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "dave" {
  member_id         = %q
  remove_on_destroy = true
}
`, memberID),
			},
			{
				PreConfig: func() {
					mock.mu.Lock()
					mock.failNextDeleteLastAdmin = true
					mock.mu.Unlock()
				},
				Config:      providerCfg,
				ExpectError: regexp.MustCompile(`HTTP 409 \(last_admin\)`),
			},
		},
	})
}

func TestMemberResourceInvalidImportID(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
		userID   = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	)

	mock := newMemberMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "eve@example.com", "Eve", true, []string{"customer-viewer"}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member" "eve" {
  member_id = %q
}
`, memberID),
			},
			{
				ResourceName:  "optimi_member.eve",
				ImportState:   true,
				ImportStateId: "missing-slash",
				ExpectError:   regexp.MustCompile(`Invalid Import ID`),
			},
		},
	})
}
