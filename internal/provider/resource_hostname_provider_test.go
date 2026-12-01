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

type hostnameProviderMockServer struct {
	mu                    sync.Mutex
	hosts                 map[string]platformapi.Host
	bindings              map[string]platformapi.HostnameProviderBinding
	tenants               map[string]string
	nextID                int
	upsertCalls           int
	deleteCalls           int
	missingTenantHeader   bool
	missingIdempotencyKey bool
}

func newHostnameProviderMockServer() *hostnameProviderMockServer {
	return &hostnameProviderMockServer{
		hosts:    make(map[string]platformapi.Host),
		bindings: make(map[string]platformapi.HostnameProviderBinding),
		tenants:  make(map[string]string),
	}
}

func (m *hostnameProviderMockServer) seedHost(tenantID string, host platformapi.Host) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hosts[host.Id] = host
	m.tenants[host.Id] = tenantID
}

func (m *hostnameProviderMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/hostname-providers", m.handleUpsert)
	mux.HandleFunc("GET /v1/hostname-providers", m.handleList)
	mux.HandleFunc("DELETE /v1/hostname-providers/{bindingId}", m.handleDelete)
	mux.HandleFunc("GET /v1/hosts/{hostId}", m.handleGetHost)
	return mux
}

func (m *hostnameProviderMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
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

func (m *hostnameProviderMockServer) hostByName(tenantID, hostname string) (platformapi.Host, bool) {
	for id, host := range m.hosts {
		if m.tenants[id] == tenantID && host.Hostname == hostname {
			return host, true
		}
	}
	return platformapi.Host{}, false
}

func (m *hostnameProviderMockServer) handleUpsert(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}
	var body platformapi.UpsertHostnameProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Hostname == "" || body.ProviderAccountId == "" {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "hostname and providerAccountId are required")
		return
	}
	host, exists := m.hostByName(tenant, body.Hostname)
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "hostname inventory row not found")
		return
	}

	m.upsertCalls++
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	code := "cloudflare"
	display := "Cloudflare"
	external := "external-account"
	binding := platformapi.HostnameProviderBinding{
		HostnameId:          host.Id,
		ProviderAccountId:   body.ProviderAccountId,
		ProviderZoneId:      body.ProviderZoneId,
		ProviderCode:        &code,
		ProviderDisplayName: &display,
		ExternalAccountId:   &external,
		Active:              body.Active == nil || *body.Active,
		CreatedAt:           &now,
		UpdatedAt:           &now,
	}
	for id, existing := range m.bindings {
		if existing.HostnameId == host.Id && existing.ProviderAccountId == body.ProviderAccountId {
			binding.Id = id
			binding.CreatedAt = existing.CreatedAt
			m.bindings[id] = binding
			m.tenants[id] = tenant
			writeJSON(w, http.StatusOK, binding)
			return
		}
	}
	m.nextID++
	binding.Id = fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID)
	m.bindings[binding.Id] = binding
	m.tenants[binding.Id] = tenant
	writeJSON(w, http.StatusOK, binding)
}

func (m *hostnameProviderMockServer) handleList(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, false)
	if !ok {
		return
	}
	hostnameID := r.URL.Query().Get("hostnameId")
	items := make([]platformapi.HostnameProviderBinding, 0, len(m.bindings))
	for id, binding := range m.bindings {
		if m.tenants[id] != tenant {
			continue
		}
		if hostnameID != "" && binding.HostnameId != hostnameID {
			continue
		}
		items = append(items, binding)
	}
	writeJSON(w, http.StatusOK, platformapi.HostnameProviderBindingPage{Items: items})
}

func (m *hostnameProviderMockServer) handleDelete(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}
	bindingID := r.PathValue("bindingId")
	if _, exists := m.bindings[bindingID]; !exists || m.tenants[bindingID] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "binding not found")
		return
	}
	m.deleteCalls++
	delete(m.bindings, bindingID)
	delete(m.tenants, bindingID)
	w.WriteHeader(http.StatusNoContent)
}

func (m *hostnameProviderMockServer) handleGetHost(w http.ResponseWriter, r *http.Request) {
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

func TestHostnameProviderResourceLifecycle(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "11111111-1111-1111-1111-111111111111"
		hostID    = "22222222-2222-2222-2222-222222222222"
		accountID = "33333333-3333-3333-3333-333333333333"
		zoneID    = "44444444-4444-4444-4444-444444444444"
	)
	mock := newHostnameProviderMockServer()
	mock.seedHost(tenantID, platformapi.Host{Id: hostID, Hostname: "www.example.com", Active: true})
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_hostname_provider" "cloudflare" {
  hostname            = "www.example.com"
  provider_account_id = %q
  provider_zone_id    = %q
}
`, accountID, zoneID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_hostname_provider.cloudflare", "id"),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "hostname", "www.example.com"),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "hostname_id", hostID),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "provider_account_id", accountID),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "provider_zone_id", zoneID),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "provider_code", "cloudflare"),
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "active", "true"),
				),
			},
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_hostname_provider" "cloudflare" {
  hostname            = "www.example.com"
  provider_account_id = %q
  provider_zone_id    = %q
  active              = false
}
`, accountID, zoneID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_hostname_provider.cloudflare", "active", "false"),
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
		t.Fatal("expected Idempotency-Key on upsert and delete")
	}
	if mock.upsertCalls != 2 {
		t.Fatalf("upsertCalls = %d, want 2", mock.upsertCalls)
	}
	if mock.deleteCalls != 1 {
		t.Fatalf("deleteCalls = %d, want 1", mock.deleteCalls)
	}
}

func TestHostnameProviderResourceImport(t *testing.T) {
	t.Parallel()

	const (
		tenantID  = "55555555-5555-5555-5555-555555555555"
		hostID    = "66666666-6666-6666-6666-666666666666"
		accountID = "77777777-7777-7777-7777-777777777777"
	)
	mock := newHostnameProviderMockServer()
	mock.seedHost(tenantID, platformapi.Host{Id: hostID, Hostname: "existing.example.com", Active: true})
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	// Seed the binding through the same upsert route the resource uses.
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_hostname_provider" "existing" {
  hostname            = "existing.example.com"
  provider_account_id = %q
}
`, accountID),
			},
			{
				ResourceName:      "optimi_hostname_provider.existing",
				ImportState:       true,
				ImportStateId:     tenantID + "/00000000-0000-4000-8000-000000000001",
				ImportStateVerify: false,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_hostname_provider.existing", "id", "00000000-0000-4000-8000-000000000001"),
					resource.TestCheckResourceAttr("optimi_hostname_provider.existing", "hostname", "existing.example.com"),
					resource.TestCheckResourceAttr("optimi_hostname_provider.existing", "hostname_id", hostID),
				),
			},
		},
	})
}
