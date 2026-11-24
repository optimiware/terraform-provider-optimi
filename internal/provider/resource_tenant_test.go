package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type tenantMockServer struct {
	mu                     sync.Mutex
	tenants                map[string]platformapi.TenantDetail
	nextID                 int
	now                    time.Time
	createCalls            int
	getCalls               int
	patchCalls             int
	lastCreateBody         platformapi.CreateTenantRequest
	lastPatchBody          platformapi.PatchTenantRequest
	sawTenantHeader        bool
	missingIdempotencyKey  bool
	failNextCreateConflict bool
	failNextPatchNotFound  bool
}

func newTenantMockServer() *tenantMockServer {
	return &tenantMockServer{
		tenants: make(map[string]platformapi.TenantDetail),
		now:     time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC),
	}
}

func (m *tenantMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/tenants", m.handleCreate)
	mux.HandleFunc("GET /v1/tenants/{tenantId}", m.handleGet)
	mux.HandleFunc("PATCH /v1/tenants/{tenantId}", m.handlePatch)
	return mux
}

func (m *tenantMockServer) checkCommonHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) bool {
	if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
		writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return false
	}
	if r.Header.Get(client.TenantHeader) != "" {
		m.sawTenantHeader = true
		writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted")
		return false
	}
	if requireIdempotency && r.Header.Get(client.IdempotencyKeyHeader) == "" {
		m.missingIdempotencyKey = true
		writeProblem(w, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header is required")
		return false
	}
	return true
}

func (m *tenantMockServer) handleCreate(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.checkCommonHeaders(w, r, true) {
		return
	}

	if m.failNextCreateConflict {
		m.failNextCreateConflict = false
		writeProblem(w, http.StatusConflict, "slug_already_exists", "tenant slug already exists")
		return
	}

	var body platformapi.CreateTenantRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	m.createCalls++
	m.lastCreateBody = body
	m.nextID++
	id := fmt.Sprintf("11111111-1111-1111-1111-%012d", m.nextID)

	kind := platformapi.TenantDetailKindCustomer
	if body.Kind != nil {
		kind = platformapi.TenantDetailKind(*body.Kind)
	}

	ts := m.now
	m.now = m.now.Add(time.Minute)

	detail := platformapi.TenantDetail{
		Id:                   id,
		Slug:                 body.Slug,
		DisplayName:          body.DisplayName,
		Kind:                 kind,
		Active:               true,
		ArchiveRetentionDays: 7,
		AuthOrgId:            body.AuthOrgId,
		CreatedAt:            &ts,
		UpdatedAt:            &ts,
	}
	m.tenants[id] = detail
	writeJSON(w, http.StatusCreated, detail)
}

func (m *tenantMockServer) handleGet(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.checkCommonHeaders(w, r, false) {
		return
	}

	m.getCalls++
	id := r.PathValue("tenantId")
	detail, ok := m.tenants[id]
	if !ok {
		writeProblem(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

func (m *tenantMockServer) handlePatch(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.checkCommonHeaders(w, r, true) {
		return
	}

	if m.failNextPatchNotFound {
		m.failNextPatchNotFound = false
		writeProblem(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}

	id := r.PathValue("tenantId")
	detail, ok := m.tenants[id]
	if !ok {
		writeProblem(w, http.StatusNotFound, "not_found", "tenant not found")
		return
	}

	var body platformapi.PatchTenantRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	m.patchCalls++
	m.lastPatchBody = body

	if body.DisplayName != nil {
		detail.DisplayName = *body.DisplayName
	}
	if body.Active != nil {
		detail.Active = *body.Active
	}
	if body.ArchiveRetentionDays != nil {
		detail.ArchiveRetentionDays = *body.ArchiveRetentionDays
	}

	ts := m.now
	m.now = m.now.Add(time.Minute)
	detail.UpdatedAt = &ts

	m.tenants[id] = detail
	writeJSON(w, http.StatusOK, detail)
}

func (m *tenantMockServer) deleteExternal(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.tenants, id)
}

func TestTenantResourceLifecycleAndImport(t *testing.T) {
	t.Parallel()

	mock := newTenantMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), "99999999-9999-9999-9999-999999999999")

	var tenantID string
	var patchCountAfterAPIUpdate int

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			mock.mu.Lock()
			defer mock.mu.Unlock()

			if mock.sawTenantHeader {
				return fmt.Errorf("unexpected X-Optimi-Tenant header sent on installation-wide tenant route")
			}
			if mock.missingIdempotencyKey {
				return fmt.Errorf("missing Idempotency-Key header on POST or PATCH tenant request")
			}
			detail, ok := mock.tenants[tenantID]
			if !ok {
				return fmt.Errorf("expected tenant %q to still exist in mock store", tenantID)
			}
			if detail.Active {
				return fmt.Errorf("expected tenant %q to be deactivated on destroy, still active", tenantID)
			}
			if mock.lastPatchBody.Active == nil || *mock.lastPatchBody.Active {
				return fmt.Errorf("expected destroy PATCH with active=false, got %+v", mock.lastPatchBody)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant" "acme" {
  slug         = "acme-corp"
  display_name = "Acme Corporation"
  kind         = "customer"
  plan         = "business"
  auth_org_id  = "org_acme123"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_tenant.acme", "id"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "slug", "acme-corp"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "display_name", "Acme Corporation"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "plan", "business"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "auth_org_id", "org_acme123"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "active", "true"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "archive_retention_days", "7"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "deactivate_on_destroy", "true"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "created_at", "2026-04-01T10:00:00Z"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "updated_at", "2026-04-01T10:00:00Z"),
					func(s *terraform.State) error {
						rs := s.RootModule().Resources["optimi_tenant.acme"]
						tenantID = rs.Primary.ID
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.createCalls != 1 {
							return fmt.Errorf("createCalls = %d, want 1", mock.createCalls)
						}
						if mock.patchCalls != 0 {
							return fmt.Errorf("patchCalls = %d, want 0 for default active/retention", mock.patchCalls)
						}
						if mock.lastCreateBody.Plan == nil || *mock.lastCreateBody.Plan != platformapi.CreateTenantRequestPlanBusiness {
							return fmt.Errorf("expected create plan=business, got %v", mock.lastCreateBody.Plan)
						}
						return nil
					},
				),
			},
			{
				Config: providerCfg + `
resource "optimi_tenant" "acme" {
  slug                   = "acme-corp"
  display_name           = "Acme Corp Updated"
  kind                   = "customer"
  plan                   = "business"
  auth_org_id            = "org_acme123"
  active                 = false
  archive_retention_days = 14
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant.acme", "display_name", "Acme Corp Updated"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "plan", "business"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "active", "false"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "archive_retention_days", "14"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "created_at", "2026-04-01T10:00:00Z"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "updated_at", "2026-04-01T10:01:00Z"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 1 {
							return fmt.Errorf("patchCalls = %d, want 1", mock.patchCalls)
						}
						patchCountAfterAPIUpdate = mock.patchCalls
						return nil
					},
				),
			},
			{
				// Client-only deactivate_on_destroy update must NOT call PATCH /v1/tenants/{id}.
				Config: providerCfg + `
resource "optimi_tenant" "acme" {
  slug                   = "acme-corp"
  display_name           = "Acme Corp Updated"
  kind                   = "customer"
  plan                   = "business"
  auth_org_id            = "org_acme123"
  active                 = false
  archive_retention_days = 14
  deactivate_on_destroy  = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant.acme", "deactivate_on_destroy", "false"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "updated_at", "2026-04-01T10:01:00Z"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != patchCountAfterAPIUpdate {
							return fmt.Errorf("expected no PATCH for deactivate_on_destroy-only update: got %d, want %d", mock.patchCalls, patchCountAfterAPIUpdate)
						}
						return nil
					},
				),
			},
			{
				// Flip active=true and deactivate_on_destroy=true so ImportState and CheckDestroy verify deactivation.
				Config: providerCfg + `
resource "optimi_tenant" "acme" {
  slug                   = "acme-corp"
  display_name           = "Acme Corp Updated"
  kind                   = "customer"
  plan                   = "business"
  auth_org_id            = "org_acme123"
  active                 = true
  archive_retention_days = 14
  deactivate_on_destroy  = true
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant.acme", "active", "true"),
					resource.TestCheckResourceAttr("optimi_tenant.acme", "deactivate_on_destroy", "true"),
				),
			},
			{
				ResourceName:            "optimi_tenant.acme",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"plan"},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported state, got %d", len(states))
					}
					if got := states[0].Attributes["deactivate_on_destroy"]; got != "true" {
						return fmt.Errorf("imported deactivate_on_destroy = %q, want \"true\"", got)
					}
					return nil
				},
			},
		},
	})
}

func TestTenantResourceCreateConvergesActiveAndRetention(t *testing.T) {
	t.Parallel()

	mock := newTenantMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant" "custom" {
  slug                   = "custom-retention"
  display_name           = "Custom Retention Org"
  active                 = false
  archive_retention_days = 21
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant.custom", "slug", "custom-retention"),
					resource.TestCheckResourceAttr("optimi_tenant.custom", "display_name", "Custom Retention Org"),
					resource.TestCheckResourceAttr("optimi_tenant.custom", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_tenant.custom", "active", "false"),
					resource.TestCheckResourceAttr("optimi_tenant.custom", "archive_retention_days", "21"),
					resource.TestCheckResourceAttr("optimi_tenant.custom", "deactivate_on_destroy", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.createCalls != 1 {
							return fmt.Errorf("createCalls = %d, want 1", mock.createCalls)
						}
						if mock.patchCalls != 1 {
							return fmt.Errorf("patchCalls = %d, want 1 follow-up PATCH on create", mock.patchCalls)
						}
						if mock.lastPatchBody.Active == nil || *mock.lastPatchBody.Active {
							return fmt.Errorf("expected follow-up PATCH active=false, got %v", mock.lastPatchBody.Active)
						}
						if mock.lastPatchBody.ArchiveRetentionDays == nil || *mock.lastPatchBody.ArchiveRetentionDays != 21 {
							return fmt.Errorf("expected follow-up PATCH archiveRetentionDays=21, got %v", mock.lastPatchBody.ArchiveRetentionDays)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "optimi_tenant.custom",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

func TestTenantResourceDestroyWithoutDeactivation(t *testing.T) {
	t.Parallel()

	mock := newTenantMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), "99999999-9999-9999-9999-999999999999")

	var tenantID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			mock.mu.Lock()
			defer mock.mu.Unlock()

			if mock.sawTenantHeader {
				return fmt.Errorf("unexpected X-Optimi-Tenant header sent")
			}
			if mock.patchCalls != 0 {
				return fmt.Errorf("expected 0 PATCH calls when deactivate_on_destroy=false, got %d", mock.patchCalls)
			}
			detail, ok := mock.tenants[tenantID]
			if !ok {
				return fmt.Errorf("expected tenant %q to remain in mock store", tenantID)
			}
			if !detail.Active {
				return fmt.Errorf("expected tenant %q to remain active when deactivate_on_destroy=false", tenantID)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant" "keep_active" {
  slug                  = "keep-active"
  display_name          = "Keep Active Org"
  deactivate_on_destroy = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant.keep_active", "active", "true"),
					resource.TestCheckResourceAttr("optimi_tenant.keep_active", "deactivate_on_destroy", "false"),
					func(s *terraform.State) error {
						tenantID = s.RootModule().Resources["optimi_tenant.keep_active"].Primary.ID
						return nil
					},
				),
			},
		},
	})
}

func TestTenantResourceDriftRemovalOnNotFound(t *testing.T) {
	t.Parallel()

	mock := newTenantMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), "99999999-9999-9999-9999-999999999999")

	var firstID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant" "drift" {
  slug         = "drift-org"
  display_name = "Drift Org"
}
`,
				Check: func(s *terraform.State) error {
					firstID = s.RootModule().Resources["optimi_tenant.drift"].Primary.ID
					return nil
				},
			},
			{
				PreConfig: func() {
					mock.deleteExternal(firstID)
				},
				Config: providerCfg + `
resource "optimi_tenant" "drift" {
  slug         = "drift-org"
  display_name = "Drift Org"
}
`,
				Check: func(s *terraform.State) error {
					newID := s.RootModule().Resources["optimi_tenant.drift"].Primary.ID
					if newID == "" || newID == firstID {
						return fmt.Errorf("expected recreated tenant with new ID after 404 drift, first=%q new=%q", firstID, newID)
					}
					return nil
				},
			},
		},
	})
}

func TestTenantResourceValidationAndErrors(t *testing.T) {
	t.Parallel()

	mock := newTenantMockServer()
	mock.failNextCreateConflict = true
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant" "bad_slug" {
  slug         = "Invalid_Slug"
  display_name = "Bad Slug"
}
`,
				ExpectError: regexp.MustCompile(`must start with a lowercase letter or digit`),
			},
			{
				Config: providerCfg + `
resource "optimi_tenant" "bad_kind" {
  slug         = "bad-kind"
  display_name = "Bad Kind"
  kind         = "partner"
}
`,
				ExpectError: regexp.MustCompile(`must be one of \[customer, operator\]`),
			},
			{
				Config: providerCfg + `
resource "optimi_tenant" "bad_retention" {
  slug                   = "bad-retention"
  display_name           = "Bad Retention"
  archive_retention_days = 31
}
`,
				ExpectError: regexp.MustCompile(`must be between 7 and 30`),
			},
			{
				Config: providerCfg + `
resource "optimi_tenant" "conflict" {
  slug         = "already-taken"
  display_name = "Already Taken"
}
`,
				ExpectError: regexp.MustCompile(`HTTP 409 \(slug_already_exists\):\s+tenant slug\s+already exists`),
			},
		},
	})
}

func TestTenantResourceDestroyIgnoresNotFound(t *testing.T) {
	t.Parallel()

	mock := newTenantMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), "99999999-9999-9999-9999-999999999999")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant" "gone_on_destroy" {
  slug         = "gone-on-destroy"
  display_name = "Gone On Destroy"
}
`,
				Check: func(_ *terraform.State) error {
					// Simulate the tenant disappearing between refresh and destroy PATCH.
					mock.mu.Lock()
					mock.failNextPatchNotFound = true
					mock.mu.Unlock()
					return nil
				},
			},
		},
	})
}
