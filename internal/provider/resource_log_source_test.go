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

type logSourceMock struct {
	mu                                sync.Mutex
	sources                           map[string]platformapi.LogSource
	tokens                            map[string]string
	tenants                           map[string]string
	zones                             []platformapi.ProviderZone
	nextID                            int
	created                           int
	patched                           int
	deleted                           int
	missingTenant, missingIdempotency bool
}

func newLogSourceMock() *logSourceMock {
	return &logSourceMock{
		sources: map[string]platformapi.LogSource{},
		tokens:  map[string]string{},
		tenants: map[string]string{},
		zones: []platformapi.ProviderZone{{
			Id: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", ProviderAccountId: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
			ExternalZoneId: "ext-zone", ZoneName: strPtr("maisonsdumonde.com"), Active: true,
		}},
	}
}

func strPtr(s string) *string { return &s }

func (m *logSourceMock) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/log-sources", m.create)
	mux.HandleFunc("GET /v1/log-sources/{sourceId}", m.get)
	mux.HandleFunc("PATCH /v1/log-sources/{sourceId}", m.patch)
	mux.HandleFunc("DELETE /v1/log-sources/{sourceId}", m.delete)
	mux.HandleFunc("GET /v1/log-sources/{sourceId}/token", m.token)
	mux.HandleFunc("GET /v1/provider-accounts/{accountId}/zones", m.listZones)
	return mux
}

func (m *logSourceMock) check(w http.ResponseWriter, r *http.Request, idempotency bool) (string, bool) {
	if r.Header.Get("Authorization") != "Bearer "+testBearerToken {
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

func (m *logSourceMock) create(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, true)
	if !ok {
		return
	}
	var body platformapi.CreateLogSourceRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name == "" || body.ProviderAccountId == "" {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "providerAccountId and name are required")
		return
	}
	m.nextID++
	source := platformapi.LogSource{
		Id:                fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID),
		ProviderAccountId: body.ProviderAccountId,
		Name:              body.Name,
		Status:            platformapi.LogSourceStatusActive,
	}
	if body.ProviderZoneId != nil {
		source.ZoneName = strPtr("maisonsdumonde.com")
	}
	m.created++
	m.sources[source.Id] = source
	m.tokens[source.Id] = "ingest-" + source.Id
	m.tenants[source.Id] = tenant
	writeJSON(w, http.StatusCreated, source)
}

func (m *logSourceMock) get(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, false)
	if !ok {
		return
	}
	source, exists := m.sources[r.PathValue("sourceId")]
	if !exists || m.tenants[source.Id] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "log source not found")
		return
	}
	writeJSON(w, http.StatusOK, source)
}

func (m *logSourceMock) token(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tenant, ok := m.check(w, r, false)
	if !ok {
		return
	}
	sourceID := r.PathValue("sourceId")
	if m.tenants[sourceID] != tenant {
		writeProblem(w, http.StatusNotFound, "not_found", "log source not found")
		return
	}
	writeJSON(w, http.StatusOK, platformapi.LogSourceTokenResponse{SourceId: sourceID, Token: m.tokens[sourceID]})
}

func (m *logSourceMock) patch(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, true); !ok {
		return
	}
	source, exists := m.sources[r.PathValue("sourceId")]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "log source not found")
		return
	}
	var body platformapi.PatchLogSourceRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "invalid body")
		return
	}
	m.patched++
	if body.Name != nil {
		source.Name = *body.Name
	}
	if body.Status != nil {
		source.Status = platformapi.LogSourceStatus(*body.Status)
	}
	m.sources[source.Id] = source
	writeJSON(w, http.StatusOK, source)
}

func (m *logSourceMock) delete(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, true); !ok {
		return
	}
	sourceID := r.PathValue("sourceId")
	if _, exists := m.sources[sourceID]; !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "log source not found")
		return
	}
	m.deleted++
	delete(m.sources, sourceID)
	delete(m.tokens, sourceID)
	w.WriteHeader(http.StatusNoContent)
}

func (m *logSourceMock) listZones(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.check(w, r, false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, platformapi.ProviderZonePage{Items: m.zones})
}

func TestLogSourceResourceLifecycle(t *testing.T) {
	t.Parallel()
	const tenantID = "11111111-1111-1111-1111-111111111111"
	mock := newLogSourceMock()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_log_source" "example" {
  provider_account_id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
  provider_zone_id    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
  name                = "cloudflare-http-maisonsdumonde.com"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_log_source.example", "id"),
					resource.TestCheckResourceAttr("optimi_log_source.example", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_log_source.example", "name", "cloudflare-http-maisonsdumonde.com"),
					resource.TestCheckResourceAttr("optimi_log_source.example", "status", "active"),
					resource.TestCheckResourceAttr("optimi_log_source.example", "provider_zone_id", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
					resource.TestCheckResourceAttr("optimi_log_source.example", "token", "ingest-00000000-0000-4000-8000-000000000001"),
				),
			},
			{
				Config: providerCfg + `
resource "optimi_log_source" "example" {
  provider_account_id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
  provider_zone_id    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
  name                = "cloudflare-http-main"
  status              = "paused"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_log_source.example", "name", "cloudflare-http-main"),
					resource.TestCheckResourceAttr("optimi_log_source.example", "status", "paused"),
				),
			},
		},
	})
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.missingTenant || mock.missingIdempotency {
		t.Fatal("expected X-Optimi-Tenant and Idempotency-Key")
	}
	if mock.created != 1 || mock.patched < 1 || mock.deleted != 1 {
		t.Fatalf("calls created=%d patched=%d deleted=%d", mock.created, mock.patched, mock.deleted)
	}
}

func TestLogSourceResourceImport(t *testing.T) {
	t.Parallel()
	const (
		tenantID = "22222222-2222-2222-2222-222222222222"
		sourceID = "33333333-3333-4333-8333-333333333333"
	)
	mock := newLogSourceMock()
	mock.sources[sourceID] = platformapi.LogSource{
		Id: sourceID, ProviderAccountId: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		Name: "existing", Status: platformapi.LogSourceStatusActive, ZoneName: strPtr("maisonsdumonde.com"),
	}
	mock.tokens[sourceID] = "ingest-existing"
	mock.tenants[sourceID] = tenantID
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_log_source" "existing" {
  provider_account_id = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
  name                = "temp"
}
`,
			},
			{
				ResourceName:      "optimi_log_source.existing",
				ImportState:       true,
				ImportStateId:     tenantID + "/" + sourceID,
				ImportStateVerify: false,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_log_source.existing", "id", sourceID),
					resource.TestCheckResourceAttr("optimi_log_source.existing", "provider_zone_id", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
					resource.TestCheckResourceAttr("optimi_log_source.existing", "token", "ingest-existing"),
				),
			},
		},
	})
}
