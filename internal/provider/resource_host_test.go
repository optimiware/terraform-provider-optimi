package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type hostMockServer struct {
	mu                    sync.Mutex
	hosts                 map[string]platformapi.Host
	tenants               map[string]string
	nextID                int
	createCalls           int
	patchCalls            int
	deleteCalls           int
	missingTenantHeader   bool
	missingIdempotencyKey bool
}

func newHostMockServer() *hostMockServer {
	return &hostMockServer{
		hosts:   make(map[string]platformapi.Host),
		tenants: make(map[string]string),
	}
}

func (m *hostMockServer) seed(tenantID string, host platformapi.Host) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hosts[host.Id] = host
	m.tenants[host.Id] = tenantID
}

func (m *hostMockServer) removeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.hosts {
		delete(m.hosts, id)
		delete(m.tenants, id)
	}
}

func (m *hostMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/hosts", m.handleCreate)
	mux.HandleFunc("GET /v1/hosts/{hostId}", m.handleGet)
	mux.HandleFunc("PATCH /v1/hosts/{hostId}", m.handlePatch)
	mux.HandleFunc("DELETE /v1/hosts/{hostId}", m.handleDelete)
	return mux
}

func (m *hostMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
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

func (m *hostMockServer) handleCreate(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}
	var body platformapi.CreateHostRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Hostname == "" {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "hostname is required")
		return
	}
	m.createCalls++
	m.nextID++
	created := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	host := platformapi.Host{
		Id:        fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID),
		Hostname:  body.Hostname,
		Active:    true,
		CreatedAt: &created,
	}
	m.hosts[host.Id] = host
	m.tenants[host.Id] = tenant
	writeJSON(w, http.StatusCreated, host)
}

func (m *hostMockServer) handleGet(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, false)
	if !ok {
		return
	}
	hostID := r.PathValue("hostId")
	host, exists := m.hosts[hostID]
	if !exists || m.tenants[hostID] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "hostname not found")
		return
	}
	writeJSON(w, http.StatusOK, host)
}

func (m *hostMockServer) handlePatch(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}
	hostID := r.PathValue("hostId")
	host, exists := m.hosts[hostID]
	if !exists || m.tenants[hostID] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "hostname not found")
		return
	}
	var body platformapi.PatchHostRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "invalid body")
		return
	}
	if body.Active != nil {
		host.Active = *body.Active
	}
	m.patchCalls++
	m.hosts[hostID] = host
	writeJSON(w, http.StatusOK, host)
}

func (m *hostMockServer) handleDelete(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}
	hostID := r.PathValue("hostId")
	if _, exists := m.hosts[hostID]; !exists || m.tenants[hostID] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "hostname not found")
		return
	}
	m.deleteCalls++
	delete(m.hosts, hostID)
	delete(m.tenants, hostID)
	w.WriteHeader(http.StatusNoContent)
}

func TestHostResourceLifecycle(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"
	mock := newHostMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_host" "example" {
  hostname = "www.example.com"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_host.example", "id"),
					resource.TestCheckResourceAttr("optimi_host.example", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_host.example", "hostname", "www.example.com"),
					resource.TestCheckResourceAttr("optimi_host.example", "active", "true"),
				),
			},
			{
				Config: providerCfg + `
resource "optimi_host" "example" {
  hostname = "www.example.com"
  active   = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_host.example", "active", "false"),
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
		t.Fatal("expected Idempotency-Key on create, patch and delete")
	}
	if mock.createCalls != 1 {
		t.Fatalf("createCalls = %d, want 1", mock.createCalls)
	}
	if mock.patchCalls != 1 {
		t.Fatalf("patchCalls = %d, want 1", mock.patchCalls)
	}
	if mock.deleteCalls != 1 {
		t.Fatalf("deleteCalls = %d, want 1", mock.deleteCalls)
	}
}

func TestHostResourceImport(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "22222222-2222-2222-2222-222222222222"
		hostID   = "33333333-3333-3333-3333-333333333333"
	)
	mock := newHostMockServer()
	mock.seed(tenantID, platformapi.Host{Id: hostID, Hostname: "existing.example.com", Active: true})
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				// A first apply installs the in-process provider for the later import step.
				Config: providerCfg + `
resource "optimi_host" "existing" {
  hostname = "temp.example.com"
}
`,
			},
			{
				ResourceName:      "optimi_host.existing",
				ImportState:       true,
				ImportStateId:     tenantID + "/" + hostID,
				ImportStateVerify: false,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_host.existing", "id", hostID),
					resource.TestCheckResourceAttr("optimi_host.existing", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_host.existing", "hostname", "existing.example.com"),
				),
			},
		},
	})
}

func TestHostResourceDriftRemoval(t *testing.T) {
	t.Parallel()

	const tenantID = "44444444-4444-4444-4444-444444444444"
	mock := newHostMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	cfg := providerCfg + `
resource "optimi_host" "drift" {
  hostname = "drift.example.com"
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig:          mock.removeAll,
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}
