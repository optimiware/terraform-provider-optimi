package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type providerConfigMock struct {
	mu                                         sync.Mutex
	accounts                                   map[string]platformapi.ProviderAccount
	zones                                      map[string]platformapi.ProviderZone
	tenants                                    map[string]string
	nextID                                     int
	accountCreate, accountPatch, accountDelete int
	zoneCreate, zonePatch, zoneDelete          int
	missingTenant, missingIdempotency          bool
}

func newProviderConfigMock() *providerConfigMock {
	return &providerConfigMock{
		accounts: map[string]platformapi.ProviderAccount{},
		zones:    map[string]platformapi.ProviderZone{},
		tenants:  map[string]string{},
	}
}

func (m *providerConfigMock) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/provider-accounts", m.createAccount)
	mux.HandleFunc("GET /v1/provider-accounts/{accountId}", m.getAccount)
	mux.HandleFunc("PATCH /v1/provider-accounts/{accountId}", m.patchAccount)
	mux.HandleFunc("DELETE /v1/provider-accounts/{accountId}", m.deleteAccount)
	mux.HandleFunc("POST /v1/provider-accounts/{accountId}/zones", m.createZone)
	mux.HandleFunc("GET /v1/provider-zones", m.listZones)
	mux.HandleFunc("PATCH /v1/provider-zones/{zoneId}", m.patchZone)
	mux.HandleFunc("DELETE /v1/provider-zones/{zoneId}", m.deleteZone)
	return mux
}

func (m *providerConfigMock) check(w http.ResponseWriter, r *http.Request, idempotency bool) (string, bool) {
	if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
		writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return "", false
	}
	tenant := r.Header.Get(client.TenantHeader)
	if tenant == "" {
		m.missingTenant = true
		writeProblem(w, http.StatusForbidden, "tenant_access_denied", "X-Optimi-Tenant is required")
		return "", false
	}
	if idempotency && r.Header.Get(client.IdempotencyKeyHeader) == "" {
		m.missingIdempotency = true
		writeProblem(w, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header is required")
		return "", false
	}
	return tenant, true
}

func (m *providerConfigMock) newID() string {
	m.nextID++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID)
}

func (m *providerConfigMock) createAccount(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, true)
	if !ok {
		return
	}
	var body platformapi.CreateProviderAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ProviderId == "" || body.ExternalAccountId == "" {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "providerId and externalAccountId are required")
		return
	}
	m.accountCreate++
	account := platformapi.ProviderAccount{Id: m.newID(), ProviderId: body.ProviderId, ExternalAccountId: body.ExternalAccountId, Active: true}
	m.accounts[account.Id] = account
	m.tenants[account.Id] = tenant
	writeJSON(w, http.StatusCreated, account)
}

func (m *providerConfigMock) getAccount(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, false)
	if !ok {
		return
	}
	account, exists := m.accounts[r.PathValue("accountId")]
	if !exists || m.tenants[account.Id] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "account not found")
		return
	}
	writeJSON(w, http.StatusOK, account)
}

func (m *providerConfigMock) patchAccount(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, true); !ok {
		return
	}
	account, exists := m.accounts[r.PathValue("accountId")]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "account not found")
		return
	}
	var body platformapi.PatchProviderAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Active == nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "active is required")
		return
	}
	m.accountPatch++
	account.Active = *body.Active
	m.accounts[account.Id] = account
	writeJSON(w, http.StatusOK, account)
}

func (m *providerConfigMock) deleteAccount(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, true); !ok {
		return
	}
	accountID := r.PathValue("accountId")
	if _, exists := m.accounts[accountID]; !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "account not found")
		return
	}
	m.accountDelete++
	delete(m.accounts, accountID)
	for id, zone := range m.zones {
		if zone.ProviderAccountId == accountID {
			delete(m.zones, id)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (m *providerConfigMock) createZone(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, true)
	if !ok {
		return
	}
	accountID := r.PathValue("accountId")
	if _, exists := m.accounts[accountID]; !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "account not found")
		return
	}
	var body platformapi.CreateProviderZoneRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ExternalZoneId == "" {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "externalZoneId is required")
		return
	}
	m.zoneCreate++
	zone := platformapi.ProviderZone{Id: m.newID(), ProviderAccountId: accountID, ExternalZoneId: body.ExternalZoneId, ZoneName: body.ZoneName, Active: true}
	m.zones[zone.Id] = zone
	m.tenants[zone.Id] = tenant
	writeJSON(w, http.StatusCreated, zone)
}

func (m *providerConfigMock) listZones(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, false)
	if !ok {
		return
	}
	items := []platformapi.ProviderZone{}
	for _, zone := range m.zones {
		if m.tenants[zone.Id] == tenant {
			items = append(items, zone)
		}
	}
	page := platformapi.ProviderZonePage{Items: items}
	writeJSON(w, http.StatusOK, page)
}

func (m *providerConfigMock) patchZone(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, true); !ok {
		return
	}
	zone, exists := m.zones[r.PathValue("zoneId")]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "zone not found")
		return
	}
	var body platformapi.PatchProviderZoneRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "invalid body")
		return
	}
	m.zonePatch++
	if body.Active != nil {
		zone.Active = *body.Active
	}
	if body.ZoneName != nil {
		zone.ZoneName = body.ZoneName
	}
	m.zones[zone.Id] = zone
	writeJSON(w, http.StatusOK, zone)
}

func (m *providerConfigMock) deleteZone(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, true); !ok {
		return
	}
	zoneID := r.PathValue("zoneId")
	if _, exists := m.zones[zoneID]; !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "zone not found")
		return
	}
	m.zoneDelete++
	delete(m.zones, zoneID)
	w.WriteHeader(http.StatusNoContent)
}

func TestProviderAccountResourceLifecycle(t *testing.T) {
	t.Parallel()
	const tenantID = "11111111-1111-1111-1111-111111111111"
	mock := newProviderConfigMock()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_provider_account" "example" {
  provider_id         = "533cb80a-2b9c-4eb1-b4dc-1e7868fddd1f"
  external_account_id = "da0f618e2d0a3add4d731576fa5e0107"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_provider_account.example", "id"),
					resource.TestCheckResourceAttr("optimi_provider_account.example", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_provider_account.example", "provider_id", "533cb80a-2b9c-4eb1-b4dc-1e7868fddd1f"),
					resource.TestCheckResourceAttr("optimi_provider_account.example", "external_account_id", "da0f618e2d0a3add4d731576fa5e0107"),
					resource.TestCheckResourceAttr("optimi_provider_account.example", "active", "true"),
				),
			},
			{
				Config: providerCfg + `
resource "optimi_provider_account" "example" {
  provider_id         = "533cb80a-2b9c-4eb1-b4dc-1e7868fddd1f"
  external_account_id = "da0f618e2d0a3add4d731576fa5e0107"
  active              = false
}
`,
				Check: resource.TestCheckResourceAttr("optimi_provider_account.example", "active", "false"),
			},
		},
	})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.missingTenant || mock.missingIdempotency {
		t.Fatal("expected X-Optimi-Tenant and Idempotency-Key on every request")
	}
	if mock.accountCreate != 1 || mock.accountPatch != 1 || mock.accountDelete != 1 {
		t.Fatalf("account calls create=%d patch=%d delete=%d", mock.accountCreate, mock.accountPatch, mock.accountDelete)
	}
}

func TestProviderZoneResourceLifecycle(t *testing.T) {
	t.Parallel()
	const tenantID = "22222222-2222-2222-2222-222222222222"
	mock := newProviderConfigMock()
	mock.accounts["aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"] = platformapi.ProviderAccount{
		Id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", ProviderId: "533cb80a-2b9c-4eb1-b4dc-1e7868fddd1f",
		ExternalAccountId: "account", Active: true,
	}
	mock.tenants["aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"] = tenantID
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_provider_zone" "example" {
  provider_account_id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
  external_zone_id    = "6e8adb504d28da49d0154e16ef55b498"
  zone_name           = "adagio-city.com"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_provider_zone.example", "id"),
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "provider_account_id", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "external_zone_id", "6e8adb504d28da49d0154e16ef55b498"),
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "zone_name", "adagio-city.com"),
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "active", "true"),
				),
			},
			{
				Config: providerCfg + `
resource "optimi_provider_zone" "example" {
  provider_account_id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
  external_zone_id    = "6e8adb504d28da49d0154e16ef55b498"
  zone_name           = "www.adagio-city.com"
  active              = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "zone_name", "www.adagio-city.com"),
					resource.TestCheckResourceAttr("optimi_provider_zone.example", "active", "false"),
				),
			},
		},
	})

	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.missingTenant || mock.missingIdempotency {
		t.Fatal("expected X-Optimi-Tenant and Idempotency-Key on every request")
	}
	if mock.zoneCreate != 1 || mock.zonePatch != 1 || mock.zoneDelete != 1 {
		t.Fatalf("zone calls create=%d patch=%d delete=%d", mock.zoneCreate, mock.zonePatch, mock.zoneDelete)
	}
}
