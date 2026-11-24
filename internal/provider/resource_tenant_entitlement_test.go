package provider

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type entitlementMockServer struct {
	mu                    sync.Mutex
	entitlementsByTenant  map[string]map[string]platformapi.Entitlement
	defaultsByName        map[string]platformapi.Entitlement
	listCalls             int
	patchCalls            int
	lastTenantHeader      string
	lastPatchName         string
	lastPatchBody         platformapi.PatchEntitlementRequest
	missingTenantHeader   bool
	missingIdempotencyKey bool
	failNextPatchNotFound bool
	failNextListNotFound  bool
}

func newEntitlementMockServer() *entitlementMockServer {
	f := false
	exportsDefaultLimits := map[string]any{
		"exports_per_month": float64(100),
		"retention_days":    float64(7),
	}
	smartedgeDefaultLimits := map[string]any{}

	return &entitlementMockServer{
		entitlementsByTenant: make(map[string]map[string]platformapi.Entitlement),
		defaultsByName: map[string]platformapi.Entitlement{
			"exports": {
				Id:         "aaaaaaaa-aaaa-aaaa-aaaa-000000000001",
				Name:       "exports",
				Enabled:    true,
				IsOverride: &f,
				Limits:     &exportsDefaultLimits,
			},
			"smartedge": {
				Id:         "aaaaaaaa-aaaa-aaaa-aaaa-000000000002",
				Name:       "smartedge",
				Enabled:    false,
				IsOverride: &f,
				Limits:     &smartedgeDefaultLimits,
			},
		},
	}
}

func cloneEntitlement(e platformapi.Entitlement) platformapi.Entitlement {
	out := e
	if e.IsOverride != nil {
		v := *e.IsOverride
		out.IsOverride = &v
	}
	if e.Limits != nil {
		raw, _ := json.Marshal(*e.Limits)
		var cloned map[string]any
		_ = json.Unmarshal(raw, &cloned)
		out.Limits = &cloned
	}
	return out
}

func (m *entitlementMockServer) seedTenant(tenantID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.entitlementsByTenant[tenantID] == nil {
		m.entitlementsByTenant[tenantID] = make(map[string]platformapi.Entitlement)
	}
	for name, def := range m.defaultsByName {
		m.entitlementsByTenant[tenantID][name] = cloneEntitlement(def)
	}
}

func (m *entitlementMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/entitlements", m.handleList)
	mux.HandleFunc("PATCH /v1/entitlements/{name}", m.handlePatch)
	return mux
}

func (m *entitlementMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
	if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
		writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
		return "", false
	}
	tenantID := r.Header.Get(client.TenantHeader)
	if tenantID == "" {
		m.missingTenantHeader = true
		writeProblem(w, http.StatusBadRequest, "missing_tenant", "X-Optimi-Tenant header is required")
		return "", false
	}
	m.lastTenantHeader = tenantID
	if requireIdempotency && r.Header.Get(client.IdempotencyKeyHeader) == "" {
		m.missingIdempotencyKey = true
		writeProblem(w, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header is required")
		return "", false
	}
	return tenantID, true
}

func (m *entitlementMockServer) handleList(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenantID, ok := m.checkHeaders(w, r, false)
	if !ok {
		return
	}

	m.listCalls++
	if m.failNextListNotFound {
		m.failNextListNotFound = false
		writeProblem(w, http.StatusNotFound, "tenant_not_found", "tenant not found")
		return
	}

	items := make([]platformapi.Entitlement, 0, len(m.entitlementsByTenant[tenantID]))
	for _, item := range m.entitlementsByTenant[tenantID] {
		items = append(items, cloneEntitlement(item))
	}
	writeJSON(w, http.StatusOK, items)
}

func (m *entitlementMockServer) handlePatch(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenantID, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}

	if m.failNextPatchNotFound {
		m.failNextPatchNotFound = false
		writeProblem(w, http.StatusNotFound, "entitlement_not_found", "entitlement not found")
		return
	}

	name := r.PathValue("name")
	tenantItems := m.entitlementsByTenant[tenantID]
	current, exists := tenantItems[name]
	if !exists {
		writeProblem(w, http.StatusNotFound, "entitlement_not_found", fmt.Sprintf("entitlement %q not found", name))
		return
	}

	var body platformapi.PatchEntitlementRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	inherit := body.Inherit != nil && *body.Inherit
	if inherit && (body.Enabled != nil || body.Limits != nil) {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "inherit cannot be combined with an override")
		return
	}
	if !inherit && body.Enabled == nil && body.Limits == nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", "entitlement update is empty")
		return
	}

	m.patchCalls++
	m.lastPatchName = name
	m.lastPatchBody = body

	if inherit {
		def := cloneEntitlement(m.defaultsByName[name])
		f := false
		def.IsOverride = &f
		tenantItems[name] = def
		writeJSON(w, http.StatusOK, def)
		return
	}

	updated := cloneEntitlement(current)
	t := true
	updated.IsOverride = &t
	if body.Enabled != nil {
		updated.Enabled = *body.Enabled
	}
	if body.Limits != nil {
		cloned := make(map[string]any, len(*body.Limits))
		maps.Copy(cloned, *body.Limits)
		updated.Limits = &cloned
	}
	tenantItems[name] = updated
	writeJSON(w, http.StatusOK, updated)
}

func (m *entitlementMockServer) resetExternal(tenantID, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tenantItems := m.entitlementsByTenant[tenantID]; tenantItems != nil {
		def := cloneEntitlement(m.defaultsByName[name])
		f := false
		def.IsOverride = &f
		tenantItems[name] = def
	}
}

func (m *entitlementMockServer) deleteExternal(tenantID, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tenantItems := m.entitlementsByTenant[tenantID]; tenantItems != nil {
		delete(tenantItems, name)
	}
}

func TestTenantEntitlementResourceLifecycleAndImport(t *testing.T) {
	t.Parallel()

	const (
		providerTenantID = "99999999-9999-9999-9999-999999999999"
		explicitTenantID = "11111111-1111-1111-1111-111111111111"
	)

	mock := newEntitlementMockServer()
	mock.seedTenant(explicitTenantID)
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), providerTenantID)

	var patchCountAfterCreate int

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			mock.mu.Lock()
			defer mock.mu.Unlock()

			if mock.missingTenantHeader {
				return fmt.Errorf("missing X-Optimi-Tenant header on entitlement route")
			}
			if mock.missingIdempotencyKey {
				return fmt.Errorf("missing Idempotency-Key header on PATCH entitlement request")
			}
			if mock.lastTenantHeader != explicitTenantID {
				return fmt.Errorf("last X-Optimi-Tenant = %q, want %q", mock.lastTenantHeader, explicitTenantID)
			}
			if mock.lastPatchBody.Inherit == nil || !*mock.lastPatchBody.Inherit {
				return fmt.Errorf("expected destroy PATCH with inherit=true, got %+v", mock.lastPatchBody)
			}
			if mock.lastPatchBody.Enabled != nil || mock.lastPatchBody.Limits != nil {
				return fmt.Errorf("expected destroy PATCH with inherit=true only, got %+v", mock.lastPatchBody)
			}
			item := mock.entitlementsByTenant[explicitTenantID]["exports"]
			if item.IsOverride == nil || *item.IsOverride {
				return fmt.Errorf("expected exports override to be reset on destroy, got isOverride=%v", item.IsOverride)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// Pretty-printed JSON with unsorted keys and nested objects should apply cleanly
				// without "inconsistent result after apply" or post-apply drift.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_entitlement" "exports" {
  tenant_id = %q
  name      = "exports"
  enabled   = true
  limits_json = <<-EOT
    {
      "retention_days": 30,
      "exports_per_month": 500,
      "queue": {
        "priority": 2,
        "max_outstanding_jobs": 50
      }
    }
  EOT
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "id", formatCompositeID(explicitTenantID, "exports")),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "tenant_id", explicitTenantID),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "name", "exports"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "true"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 1 {
							return fmt.Errorf("patchCalls = %d, want 1", mock.patchCalls)
						}
						if mock.lastTenantHeader != explicitTenantID {
							return fmt.Errorf("X-Optimi-Tenant = %q, want %q", mock.lastTenantHeader, explicitTenantID)
						}
						patchCountAfterCreate = mock.patchCalls
						return nil
					},
				),
			},
			{
				// Semantically identical limits_json in compact sorted form must be a no-op (no PATCH).
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_entitlement" "exports" {
  tenant_id = %q
  name      = "exports"
  enabled   = true
  limits_json = jsonencode({
    exports_per_month = 500
    queue = {
      max_outstanding_jobs = 50
      priority             = 2
    }
    retention_days = 30
  })
}
`, explicitTenantID),
				Check: func(_ *terraform.State) error {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					if mock.patchCalls != patchCountAfterCreate {
						return fmt.Errorf("expected semantic JSON equality to avoid PATCH: patchCalls = %d, want %d", mock.patchCalls, patchCountAfterCreate)
					}
					return nil
				},
			},
			{
				// Update both enabled and limits_json.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_entitlement" "exports" {
  tenant_id = %q
  name      = "exports"
  enabled   = false
  limits_json = jsonencode({
    exports_per_month = 1000
    retention_days    = 14
  })
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "false"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "limits_json", `{"exports_per_month":1000,"retention_days":14}`),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != patchCountAfterCreate+1 {
							return fmt.Errorf("patchCalls = %d, want %d", mock.patchCalls, patchCountAfterCreate+1)
						}
						return nil
					},
				),
			},
			{
				// Explicitly clear limits with an empty JSON object.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_entitlement" "exports" {
  tenant_id   = %q
  name        = "exports"
  enabled     = false
  limits_json = "{}"
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "limits_json", "{}"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
				),
			},
			{
				ResourceName:      "optimi_tenant_entitlement.exports",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateId:     formatCompositeID(explicitTenantID, "exports"),
			},
		},
	})
}

func TestTenantEntitlementResourceProviderDefaultTenantAndOmittedLimits(t *testing.T) {
	t.Parallel()

	const defaultTenantID = "88888888-8888-8888-8888-888888888888"

	mock := newEntitlementMockServer()
	mock.seedTenant(defaultTenantID)
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_entitlement" "exports" {
  name    = "exports"
  enabled = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "id", formatCompositeID(defaultTenantID, "exports")),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "tenant_id", defaultTenantID),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "false"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "limits_json", `{"exports_per_month":100,"retention_days":7}`),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.lastTenantHeader != defaultTenantID {
							return fmt.Errorf("X-Optimi-Tenant = %q, want %q", mock.lastTenantHeader, defaultTenantID)
						}
						if mock.lastPatchBody.Limits != nil {
							return fmt.Errorf("expected limits to be omitted in PATCH when limits_json is unset, got %+v", *mock.lastPatchBody.Limits)
						}
						return nil
					},
				),
			},
			{
				Config: providerCfg + `
resource "optimi_tenant_entitlement" "exports" {
  name    = "exports"
  enabled = true
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "true"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "limits_json", `{"exports_per_month":100,"retention_days":7}`),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.lastPatchBody.Limits != nil {
							return fmt.Errorf("expected limits to stay omitted in PATCH on enabled-only update, got %+v", *mock.lastPatchBody.Limits)
						}
						return nil
					},
				),
			},
		},
	})
}

func TestTenantEntitlementResourceExternalResetAndDriftRemoval(t *testing.T) {
	t.Parallel()

	const tenantID = "77777777-7777-7777-7777-777777777777"

	mock := newEntitlementMockServer()
	mock.seedTenant(tenantID)
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	var patchCallsAfterCreate int

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_entitlement" "exports" {
  name    = "exports"
  enabled = false
  limits_json = jsonencode({
    exports_per_month = 25
  })
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "false"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						patchCallsAfterCreate = mock.patchCalls
						return nil
					},
				),
			},
			{
				// External inherit reset reverts enabled=true and limits={100, 7}, isOverride=false.
				// Next apply must detect drift and reconcile override back.
				PreConfig: func() {
					mock.resetExternal(tenantID, "exports")
				},
				Config: providerCfg + `
resource "optimi_tenant_entitlement" "exports" {
  name    = "exports"
  enabled = false
  limits_json = jsonencode({
    exports_per_month = 25
  })
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "false"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "limits_json", `{"exports_per_month":25}`),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != patchCallsAfterCreate+1 {
							return fmt.Errorf("expected drift reconciliation PATCH after external reset: got %d, want %d", mock.patchCalls, patchCallsAfterCreate+1)
						}
						return nil
					},
				),
			},
			{
				// External 404 on GET /v1/entitlements removes resource from state; re-apply re-creates it.
				PreConfig: func() {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					mock.failNextListNotFound = true
				},
				Config: providerCfg + `
resource "optimi_tenant_entitlement" "exports" {
  name    = "exports"
  enabled = false
  limits_json = jsonencode({
    exports_per_month = 25
  })
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "enabled", "false"),
					resource.TestCheckResourceAttr("optimi_tenant_entitlement.exports", "is_override", "true"),
				),
			},
			{
				// Missing from GET /v1/entitlements list removes resource from state.
				PreConfig: func() {
					mock.deleteExternal(tenantID, "exports")
				},
				Config: providerCfg,
			},
		},
	})
}

func TestTenantEntitlementResourceDestroyIgnoresNotFound(t *testing.T) {
	t.Parallel()

	const tenantID = "66666666-6666-6666-6666-666666666666"

	mock := newEntitlementMockServer()
	mock.seedTenant(tenantID)
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_entitlement" "smartedge" {
  name    = "smartedge"
  enabled = true
}
`,
			},
			{
				PreConfig: func() {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					mock.failNextPatchNotFound = true
				},
				Config: providerCfg,
			},
		},
	})
}

func TestTenantEntitlementResourceErrorsAndValidation(t *testing.T) {
	t.Parallel()

	const tenantID = "55555555-5555-5555-5555-555555555555"

	mock := newEntitlementMockServer()
	mock.seedTenant(tenantID)
	_, providerCfgNoTenant := mockPlatformServer(t, mock.handler())
	_, providerCfgWithTenant := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfgNoTenant + `
resource "optimi_tenant_entitlement" "missing_tenant" {
  name    = "smartedge"
  enabled = true
}
`,
				ExpectError: regexp.MustCompile(`Missing Tenant ID`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_entitlement" "array_limits" {
  name        = "exports"
  enabled     = true
  limits_json = "[1, 2, 3]"
}
`,
				ExpectError: regexp.MustCompile(`Invalid Entitlement Limits JSON`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_entitlement" "null_limits" {
  name        = "exports"
  enabled     = true
  limits_json = "null"
}
`,
				ExpectError: regexp.MustCompile(`Invalid Entitlement Limits JSON`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_entitlement" "malformed_limits" {
  name        = "exports"
  enabled     = true
  limits_json = "{\"a\": 1} trailing"
}
`,
				ExpectError: regexp.MustCompile(`Invalid Entitlement Limits JSON`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_entitlement" "unknown_entitlement" {
  name    = "does_not_exist"
  enabled = true
}
`,
				ExpectError: regexp.MustCompile(`entitlement_not_found`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_entitlement" "import_bad" {
  name    = "smartedge"
  enabled = true
}
`,
			},
			{
				ResourceName:  "optimi_tenant_entitlement.import_bad",
				ImportState:   true,
				ImportStateId: "invalid-id-without-slash",
				ExpectError:   regexp.MustCompile(`Invalid Import ID`),
			},
		},
	})
}
