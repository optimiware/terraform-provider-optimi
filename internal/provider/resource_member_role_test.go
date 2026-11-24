package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type memberRoleMockServer struct {
	mu                      sync.Mutex
	members                 map[string]platformapi.Member
	putCalls                int
	getCalls                int
	deleteCalls             int
	missingTenantHeader     bool
	missingIdempotencyKey   bool
	failNextPutNotGrantable bool
	failNextDeleteLastAdmin bool
}

func newMemberRoleMockServer() *memberRoleMockServer {
	return &memberRoleMockServer{
		members: make(map[string]platformapi.Member),
	}
}

func (m *memberRoleMockServer) seed(tenantID string, member platformapi.Member) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.members[tenantID+"/"+member.Id] = member
}

func (m *memberRoleMockServer) removeMember(tenantID, memberID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.members, tenantID+"/"+memberID)
}

func (m *memberRoleMockServer) setRoles(tenantID, memberID string, roles []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenantID + "/" + memberID
	if member, ok := m.members[key]; ok {
		member.Roles = slices.Clone(roles)
		m.members[key] = member
	}
}

func (m *memberRoleMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/members/{memberId}", m.handleGet)
	mux.HandleFunc("PUT /v1/members/{memberId}/roles/{role}", m.handlePutRole)
	mux.HandleFunc("DELETE /v1/members/{memberId}/roles/{role}", m.handleDeleteRole)
	return mux
}

func (m *memberRoleMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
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

func (m *memberRoleMockServer) handleGet(w http.ResponseWriter, r *http.Request) {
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

func (m *memberRoleMockServer) handlePutRole(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}
	if m.failNextPutNotGrantable {
		m.failNextPutNotGrantable = false
		writeProblem(w, http.StatusForbidden, "role_not_grantable", "caller cannot grant requested role")
		return
	}

	m.putCalls++
	memberID := r.PathValue("memberId")
	role := r.PathValue("role")
	key := tenant + "/" + memberID
	member, exists := m.members[key]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	if !slices.Contains(member.Roles, role) {
		member.Roles = append(member.Roles, role)
	}
	m.members[key] = member
	w.WriteHeader(http.StatusNoContent)
}

func (m *memberRoleMockServer) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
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

	m.deleteCalls++
	memberID := r.PathValue("memberId")
	role := r.PathValue("role")
	key := tenant + "/" + memberID
	member, exists := m.members[key]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	member.Roles = slices.DeleteFunc(slices.Clone(member.Roles), func(r string) bool { return r == role })
	m.members[key] = member
	w.WriteHeader(http.StatusNoContent)
}

func TestMemberRoleResourceLifecycleAndImport(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "22222222-2222-2222-2222-222222222222"
		userID   = "33333333-3333-3333-3333-333333333333"
	)

	mock := newMemberRoleMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "alice@example.com", "Alice", true, []string{"customer-admin"}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_role" "viewer" {
  member_id = %q
  role      = "customer-viewer"
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member_role.viewer", "id", tenantID+"/"+memberID+"/customer-viewer"),
					resource.TestCheckResourceAttr("optimi_member_role.viewer", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_member_role.viewer", "member_id", memberID),
					resource.TestCheckResourceAttr("optimi_member_role.viewer", "role", "customer-viewer"),
				),
			},
			{
				ResourceName:      "optimi_member_role.viewer",
				ImportState:       true,
				ImportStateId:     tenantID + "/" + memberID + "/customer-viewer",
				ImportStateVerify: true,
			},
			{
				// Changing role forces replacement (DELETE customer-viewer + PUT custom-ops).
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_role" "viewer" {
  member_id = %q
  role      = "custom-ops"
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member_role.viewer", "id", tenantID+"/"+memberID+"/custom-ops"),
					resource.TestCheckResourceAttr("optimi_member_role.viewer", "role", "custom-ops"),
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
		t.Fatal("expected Idempotency-Key on every PUT and DELETE")
	}
	if mock.putCalls != 2 {
		t.Fatalf("putCalls = %d, want 2", mock.putCalls)
	}
	if mock.deleteCalls != 2 {
		t.Fatalf("deleteCalls = %d, want 2", mock.deleteCalls)
	}
	if roles := mock.members[tenantID+"/"+memberID].Roles; !slices.Equal(roles, []string{"customer-admin"}) {
		t.Fatalf("remaining server roles = %v, want [customer-admin]", roles)
	}
}

func TestMemberRoleResourceDriftRemoval(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "44444444-4444-4444-4444-444444444444"
		userID   = "55555555-5555-5555-5555-555555555555"
	)

	mock := newMemberRoleMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "bob@example.com", "Bob", true, []string{}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	cfg := providerCfg + fmt.Sprintf(`
resource "optimi_member_role" "ops" {
  member_id = %q
  role      = "custom-ops"
}
`, memberID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
			},
			{
				// Role removed externally while member still exists -> removed from state, plans recreate.
				PreConfig: func() {
					mock.setRoles(tenantID, memberID, []string{"customer-viewer"})
				},
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Member deleted externally (404) -> removed from state, plans recreate.
				PreConfig: func() {
					mock.removeMember(tenantID, memberID)
				},
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Re-seed member so final destroy succeeds cleanly.
				PreConfig: func() {
					mock.seed(tenantID, testMemberFixture(memberID, userID, "bob@example.com", "Bob", true, []string{"custom-ops"}))
				},
				Config: cfg,
			},
		},
	})
}

func TestMemberRoleResourceErrors(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "66666666-6666-6666-6666-666666666666"
		userID   = "77777777-7777-7777-7777-777777777777"
	)

	mock := newMemberRoleMockServer()
	mock.seed(tenantID, testMemberFixture(memberID, userID, "carol@example.com", "Carol", true, []string{}))

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				// 403 role_not_grantable on PUT.
				PreConfig: func() {
					mock.mu.Lock()
					mock.failNextPutNotGrantable = true
					mock.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_role" "admin" {
  member_id = %q
  role      = "customer-admin"
}
`, memberID),
				ExpectError: regexp.MustCompile(`HTTP 403 \(role_not_grantable\)`),
			},
			{
				// Succeeds once flag cleared.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_role" "admin" {
  member_id = %q
  role      = "customer-admin"
}
`, memberID),
			},
			{
				// Invalid import ID rejected.
				ResourceName:  "optimi_member_role.admin",
				ImportState:   true,
				ImportStateId: tenantID + "/" + memberID,
				ExpectError:   regexp.MustCompile(`Invalid Import ID`),
			},
			{
				// 409 last_admin on DELETE.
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
