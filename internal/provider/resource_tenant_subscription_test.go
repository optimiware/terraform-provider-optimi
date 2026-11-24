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

type subscriptionMockServer struct {
	mu                    sync.Mutex
	subsByTenant          map[string]map[string]platformapi.Subscription
	nextID                int
	now                   time.Time
	listCalls             int
	createCalls           int
	patchCalls            int
	lastTenantHeader      string
	lastCreateBody        platformapi.CreateSubscriptionRequest
	lastPatchBody         platformapi.PatchSubscriptionRequest
	missingTenantHeader   bool
	missingIdempotencyKey bool
	failNextCreateProblem bool
	failNextPatchProblem  bool
	failNextPatchNotFound bool
	failNextListNotFound  bool
}

func newSubscriptionMockServer() *subscriptionMockServer {
	return &subscriptionMockServer{
		subsByTenant: make(map[string]map[string]platformapi.Subscription),
		now:          time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC),
	}
}

func (m *subscriptionMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/subscriptions", m.handleList)
	mux.HandleFunc("POST /v1/subscriptions", m.handleCreate)
	mux.HandleFunc("PATCH /v1/subscriptions/{subscriptionId}", m.handlePatch)
	return mux
}

func (m *subscriptionMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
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

func (m *subscriptionMockServer) handleList(w http.ResponseWriter, r *http.Request) {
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

	subs := make([]platformapi.Subscription, 0, len(m.subsByTenant[tenantID]))
	for _, sub := range m.subsByTenant[tenantID] {
		subs = append(subs, sub)
	}
	writeJSON(w, http.StatusOK, subs)
}

func (m *subscriptionMockServer) handleCreate(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenantID, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}

	if m.failNextCreateProblem {
		m.failNextCreateProblem = false
		writeProblem(w, http.StatusBadRequest, "unknown_edition", "unknown edition \"invalid-tier\"")
		return
	}

	var body platformapi.CreateSubscriptionRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	m.createCalls++
	m.lastCreateBody = body
	m.nextID++
	id := fmt.Sprintf("22222222-2222-2222-2222-%012d", m.nextID)

	ts := m.now
	m.now = m.now.Add(time.Minute)

	sub := platformapi.Subscription{
		Id:        id,
		Plan:      body.Plan,
		Status:    platformapi.SubscriptionStatusActive,
		CreatedAt: &ts,
	}
	if m.subsByTenant[tenantID] == nil {
		m.subsByTenant[tenantID] = make(map[string]platformapi.Subscription)
	}
	m.subsByTenant[tenantID][id] = sub
	writeJSON(w, http.StatusCreated, sub)
}

func (m *subscriptionMockServer) handlePatch(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenantID, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}

	if m.failNextPatchNotFound {
		m.failNextPatchNotFound = false
		writeProblem(w, http.StatusNotFound, "not_found", "subscription not found")
		return
	}
	if m.failNextPatchProblem {
		m.failNextPatchProblem = false
		writeProblem(w, http.StatusConflict, "status_transition_denied", "cannot transition subscription status right now")
		return
	}

	subID := r.PathValue("subscriptionId")
	tenantSubs := m.subsByTenant[tenantID]
	sub, exists := tenantSubs[subID]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "subscription not found")
		return
	}

	var body platformapi.PatchSubscriptionRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	m.patchCalls++
	m.lastPatchBody = body
	if body.Status != nil {
		sub.Status = platformapi.SubscriptionStatus(*body.Status)
	}
	tenantSubs[subID] = sub
	writeJSON(w, http.StatusOK, sub)
}

func (m *subscriptionMockServer) deleteExternal(tenantID, subID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tenantSubs := m.subsByTenant[tenantID]; tenantSubs != nil {
		delete(tenantSubs, subID)
	}
}

func TestTenantSubscriptionResourceLifecycleAndImport(t *testing.T) {
	t.Parallel()

	const (
		providerTenantID = "99999999-9999-9999-9999-999999999999"
		explicitTenantID = "11111111-1111-1111-1111-111111111111"
	)

	mock := newSubscriptionMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), providerTenantID)

	var subID string
	var patchCountAfterStatusUpdate int

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			mock.mu.Lock()
			defer mock.mu.Unlock()

			if mock.missingTenantHeader {
				return fmt.Errorf("missing X-Optimi-Tenant header on subscription route")
			}
			if mock.missingIdempotencyKey {
				return fmt.Errorf("missing Idempotency-Key header on POST or PATCH subscription request")
			}
			if mock.lastTenantHeader != explicitTenantID {
				return fmt.Errorf("last X-Optimi-Tenant = %q, want %q", mock.lastTenantHeader, explicitTenantID)
			}
			sub, ok := mock.subsByTenant[explicitTenantID][subID]
			if !ok {
				return fmt.Errorf("expected subscription %q under tenant %q", subID, explicitTenantID)
			}
			if sub.Status != platformapi.SubscriptionStatusCancelled {
				return fmt.Errorf("expected subscription %q to be cancelled on destroy, got %q", subID, sub.Status)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_subscription" "acme" {
  tenant_id = %q
  plan      = "business"
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("optimi_tenant_subscription.acme", "id"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "tenant_id", explicitTenantID),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "plan", "business"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "status", "active"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "cancel_on_destroy", "true"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "created_at", "2026-04-02T12:00:00Z"),
					func(s *terraform.State) error {
						subID = s.RootModule().Resources["optimi_tenant_subscription.acme"].Primary.ID
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.createCalls != 1 {
							return fmt.Errorf("createCalls = %d, want 1", mock.createCalls)
						}
						if mock.patchCalls != 0 {
							return fmt.Errorf("patchCalls = %d, want 0 when status is omitted", mock.patchCalls)
						}
						if mock.lastTenantHeader != explicitTenantID {
							return fmt.Errorf("X-Optimi-Tenant = %q, want %q", mock.lastTenantHeader, explicitTenantID)
						}
						return nil
					},
				),
			},
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_subscription" "acme" {
  tenant_id = %q
  plan      = "business"
  status    = "paused"
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "status", "paused"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != 1 {
							return fmt.Errorf("patchCalls = %d, want 1", mock.patchCalls)
						}
						if mock.lastPatchBody.Status == nil || *mock.lastPatchBody.Status != platformapi.PatchSubscriptionRequestStatusPaused {
							return fmt.Errorf("lastPatchBody.Status = %v, want paused", mock.lastPatchBody.Status)
						}
						patchCountAfterStatusUpdate = mock.patchCalls
						return nil
					},
				),
			},
			{
				// Client-only cancel_on_destroy change must NOT send a PATCH request.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_subscription" "acme" {
  tenant_id         = %q
  plan              = "business"
  status            = "paused"
  cancel_on_destroy = false
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "cancel_on_destroy", "false"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.patchCalls != patchCountAfterStatusUpdate {
							return fmt.Errorf("expected no PATCH for cancel_on_destroy-only update: got %d, want %d", mock.patchCalls, patchCountAfterStatusUpdate)
						}
						return nil
					},
				),
			},
			{
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_tenant_subscription" "acme" {
  tenant_id         = %q
  plan              = "business"
  status            = "active"
  cancel_on_destroy = true
}
`, explicitTenantID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "status", "active"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.acme", "cancel_on_destroy", "true"),
				),
			},
			{
				ResourceName:      "optimi_tenant_subscription.acme",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					rs := s.RootModule().Resources["optimi_tenant_subscription.acme"]
					return formatCompositeID(explicitTenantID, rs.Primary.ID), nil
				},
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					if len(states) != 1 {
						return fmt.Errorf("expected 1 imported state, got %d", len(states))
					}
					if got := states[0].Attributes["cancel_on_destroy"]; got != "true" {
						return fmt.Errorf("imported cancel_on_destroy = %q, want \"true\"", got)
					}
					if got := states[0].Attributes["tenant_id"]; got != explicitTenantID {
						return fmt.Errorf("imported tenant_id = %q, want %q", got, explicitTenantID)
					}
					return nil
				},
			},
		},
	})
}

func TestTenantSubscriptionResourceProviderDefaultTenantAndInitialStatus(t *testing.T) {
	t.Parallel()

	const defaultTenantID = "88888888-8888-8888-8888-888888888888"

	mock := newSubscriptionMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_subscription" "default_tenant" {
  plan   = "enterprise"
  status = "paused"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_subscription.default_tenant", "tenant_id", defaultTenantID),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.default_tenant", "plan", "enterprise"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.default_tenant", "status", "paused"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.default_tenant", "cancel_on_destroy", "true"),
					func(_ *terraform.State) error {
						mock.mu.Lock()
						defer mock.mu.Unlock()
						if mock.createCalls != 1 {
							return fmt.Errorf("createCalls = %d, want 1", mock.createCalls)
						}
						if mock.patchCalls != 1 {
							return fmt.Errorf("patchCalls = %d, want 1 follow-up PATCH for initial status", mock.patchCalls)
						}
						if mock.lastTenantHeader != defaultTenantID {
							return fmt.Errorf("X-Optimi-Tenant = %q, want %q", mock.lastTenantHeader, defaultTenantID)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "optimi_tenant_subscription.default_tenant",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					rs := s.RootModule().Resources["optimi_tenant_subscription.default_tenant"]
					return formatCompositeID(defaultTenantID, rs.Primary.ID), nil
				},
			},
		},
	})
}

func TestTenantSubscriptionResourceCreatePartialStateOnFollowUpPatchError(t *testing.T) {
	t.Parallel()

	const tenantID = "77777777-7777-7777-7777-777777777777"

	mock := newSubscriptionMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					mock.failNextPatchProblem = true
				},
				Config: providerCfg + `
resource "optimi_tenant_subscription" "partial" {
  plan   = "business"
  status = "paused"
}
`,
				ExpectError: regexp.MustCompile(`status_transition_denied`),
			},
			{
				// Second apply replaces the tainted partial-state subscription (cancelling
				// the first subscription instead of leaving it orphaned) and converges status.
				Config: providerCfg + `
resource "optimi_tenant_subscription" "partial" {
  plan   = "business"
  status = "paused"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_subscription.partial", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.partial", "status", "paused"),
					func(s *terraform.State) error {
						currentID := s.RootModule().Resources["optimi_tenant_subscription.partial"].Primary.ID
						mock.mu.Lock()
						defer mock.mu.Unlock()
						const firstID = "22222222-2222-2222-2222-000000000001"
						first, ok := mock.subsByTenant[tenantID][firstID]
						if !ok {
							return fmt.Errorf("expected partially created subscription %q in mock store", firstID)
						}
						if first.Status != platformapi.SubscriptionStatusCancelled {
							return fmt.Errorf("expected partially created subscription %q to be cancelled during taint replacement, got %q", firstID, first.Status)
						}
						if currentID == firstID {
							return fmt.Errorf("expected new subscription ID after taint replacement, still %q", currentID)
						}
						return nil
					},
				),
			},
		},
	})
}

func TestTenantSubscriptionResourceDestroyWithoutCancellation(t *testing.T) {
	t.Parallel()

	const tenantID = "66666666-6666-6666-6666-666666666666"

	mock := newSubscriptionMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	var subID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		CheckDestroy: func(_ *terraform.State) error {
			mock.mu.Lock()
			defer mock.mu.Unlock()

			if mock.patchCalls != 0 {
				return fmt.Errorf("expected 0 PATCH calls when cancel_on_destroy=false, got %d", mock.patchCalls)
			}
			sub, ok := mock.subsByTenant[tenantID][subID]
			if !ok {
				return fmt.Errorf("expected subscription %q to remain in mock store", subID)
			}
			if sub.Status != platformapi.SubscriptionStatusActive {
				return fmt.Errorf("expected subscription %q to stay active, got %q", subID, sub.Status)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_subscription" "keep" {
  plan              = "essential"
  cancel_on_destroy = false
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_tenant_subscription.keep", "status", "active"),
					resource.TestCheckResourceAttr("optimi_tenant_subscription.keep", "cancel_on_destroy", "false"),
					func(s *terraform.State) error {
						subID = s.RootModule().Resources["optimi_tenant_subscription.keep"].Primary.ID
						return nil
					},
				),
			},
		},
	})
}

func TestTenantSubscriptionResourceDriftRemoval(t *testing.T) {
	t.Parallel()

	const tenantID = "55555555-5555-5555-5555-555555555555"

	mock := newSubscriptionMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	var firstID string
	var secondID string

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_subscription" "drift" {
  plan = "free"
}
`,
				Check: func(s *terraform.State) error {
					firstID = s.RootModule().Resources["optimi_tenant_subscription.drift"].Primary.ID
					return nil
				},
			},
			{
				// Absent from GET /v1/subscriptions list -> removed from state and recreated.
				PreConfig: func() {
					mock.deleteExternal(tenantID, firstID)
				},
				Config: providerCfg + `
resource "optimi_tenant_subscription" "drift" {
  plan = "free"
}
`,
				Check: func(s *terraform.State) error {
					secondID = s.RootModule().Resources["optimi_tenant_subscription.drift"].Primary.ID
					if secondID == "" || secondID == firstID {
						return fmt.Errorf("expected recreated subscription ID after absence drift: first=%q second=%q", firstID, secondID)
					}
					return nil
				},
			},
			{
				// 404 on GET /v1/subscriptions -> removed from state and recreated.
				PreConfig: func() {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					mock.failNextListNotFound = true
				},
				Config: providerCfg + `
resource "optimi_tenant_subscription" "drift" {
  plan = "free"
}
`,
				Check: func(s *terraform.State) error {
					thirdID := s.RootModule().Resources["optimi_tenant_subscription.drift"].Primary.ID
					if thirdID == "" || thirdID == secondID {
						return fmt.Errorf("expected recreated subscription ID after 404 drift: second=%q third=%q", secondID, thirdID)
					}
					return nil
				},
			},
		},
	})
}

func TestTenantSubscriptionResourceDestroyIgnoresNotFound(t *testing.T) {
	t.Parallel()

	const tenantID = "44444444-4444-4444-4444-444444444444"

	mock := newSubscriptionMockServer()
	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_tenant_subscription" "vanished" {
  plan = "essential"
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

func TestTenantSubscriptionResourceErrorsAndValidation(t *testing.T) {
	t.Parallel()

	mock := newSubscriptionMockServer()
	_, providerCfgNoTenant := mockPlatformServer(t, mock.handler())
	_, providerCfgWithTenant := mockPlatformServerWithTenant(t, mock.handler(), "33333333-3333-3333-3333-333333333333")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfgNoTenant + `
resource "optimi_tenant_subscription" "missing_tenant" {
  plan = "business"
}
`,
				ExpectError: regexp.MustCompile(`Missing Tenant ID`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_subscription" "bad_status" {
  plan   = "business"
  status = "suspended"
}
`,
				ExpectError: regexp.MustCompile(`Invalid Attribute Value`),
			},
			{
				PreConfig: func() {
					mock.mu.Lock()
					defer mock.mu.Unlock()
					mock.failNextCreateProblem = true
				},
				Config: providerCfgWithTenant + `
resource "optimi_tenant_subscription" "bad_plan" {
  plan = "invalid-tier"
}
`,
				ExpectError: regexp.MustCompile(`unknown_edition`),
			},
			{
				Config: providerCfgWithTenant + `
resource "optimi_tenant_subscription" "import_bad" {
  plan = "free"
}
`,
			},
			{
				ResourceName:  "optimi_tenant_subscription.import_bad",
				ImportState:   true,
				ImportStateId: "not-a-composite-id",
				ExpectError:   regexp.MustCompile(`Invalid Import ID`),
			},
		},
	})
}
