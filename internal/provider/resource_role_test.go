package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type mockRoleStore struct {
	mu           sync.Mutex
	roles        map[string]platformapi.Role
	sawTenantHdr bool

	createCalls []platformapi.CreateRoleRequest
	putRawJSON  []map[string]any
	putCalls    []platformapi.ReplaceRoleRequest
	deleteCalls []struct {
		name   string
		reason string
	}

	// Optional fault injection hooks.
	nextCreateErr *mockProblem
	nextPutErr    *mockProblem
	nextDeleteErr *mockProblem
	roleInUse     map[string]bool
}

type mockProblem struct {
	status int
	code   string
	detail string
}

func newMockRoleStore() *mockRoleStore {
	return &mockRoleStore{
		roles: map[string]platformapi.Role{
			"platform-admin": {
				Name:        "platform-admin",
				Kind:        platformapi.RoleKindStaff,
				Builtin:     true,
				Label:       "Platform Administrator",
				Description: "Built-in staff administrator role.",
				Scopes:      []string{"platform:admin:access"},
				Version:     1,
			},
			"customer-viewer": {
				Name:        "customer-viewer",
				Kind:        platformapi.RoleKindCustomer,
				Builtin:     true,
				Label:       "Customer Viewer",
				Description: "Built-in customer viewer role.",
				Scopes:      []string{"analytics:logs:read"},
				Version:     1,
			},
		},
		roleInUse: make(map[string]bool),
	}
}

func (s *mockRoleStore) handler() http.Handler {
	mux := http.NewServeMux()

	checkNoTenant := func(w http.ResponseWriter, r *http.Request) bool {
		if len(r.Header.Values(client.TenantHeader)) > 0 {
			s.mu.Lock()
			s.sawTenantHdr = true
			s.mu.Unlock()
			http.Error(w, "role management takes no tenant selection", http.StatusForbidden)
			return false
		}
		return true
	}

	mux.HandleFunc("GET /v1/roles", func(w http.ResponseWriter, r *http.Request) {
		if !checkNoTenant(w, r) {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		out := make([]platformapi.Role, 0, len(s.roles))
		for _, role := range s.roles {
			out = append(out, role)
		}
		slices.SortFunc(out, func(a, b platformapi.Role) int {
			if a.Builtin != b.Builtin {
				if a.Builtin {
					return -1
				}
				return 1
			}
			if a.Name < b.Name {
				return -1
			}
			if a.Name > b.Name {
				return 1
			}
			return 0
		})
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /v1/roles", func(w http.ResponseWriter, r *http.Request) {
		if !checkNoTenant(w, r) {
			return
		}
		var body platformapi.CreateRoleRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.createCalls = append(s.createCalls, body)

		if s.nextCreateErr != nil {
			err := s.nextCreateErr
			s.nextCreateErr = nil
			writeProblem(w, err.status, err.code, err.detail)
			return
		}

		if _, exists := s.roles[body.Name]; exists {
			writeProblem(w, http.StatusConflict, "role_exists", "a role with this name already exists")
			return
		}

		scopes := slices.Clone(body.Scopes)
		slices.Sort(scopes)
		desc := ""
		if body.Description != nil {
			desc = *body.Description
		}
		created := platformapi.Role{
			Name:        body.Name,
			Kind:        platformapi.RoleKind(body.Kind),
			Builtin:     false,
			Label:       body.Label,
			Description: desc,
			Scopes:      scopes,
			Version:     1,
		}
		s.roles[created.Name] = created
		writeJSON(w, http.StatusCreated, created)
	})

	mux.HandleFunc("PUT /v1/roles/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !checkNoTenant(w, r) {
			return
		}
		name := r.PathValue("name")
		rawBytes, err := io.ReadAll(r.Body)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		var rawMap map[string]any
		if err := json.Unmarshal(rawBytes, &rawMap); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		// Match Platform's strict requirement that description key MUST be present.
		if _, hasDesc := rawMap["description"]; !hasDesc {
			writeProblem(w, http.StatusBadRequest, "invalid_request", "description is required: a save replaces it, so send it even when it is empty")
			return
		}

		var body platformapi.ReplaceRoleRequest
		if err := json.Unmarshal(rawBytes, &body); err != nil {
			writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.putRawJSON = append(s.putRawJSON, rawMap)
		s.putCalls = append(s.putCalls, body)

		if s.nextPutErr != nil {
			err := s.nextPutErr
			s.nextPutErr = nil
			writeProblem(w, err.status, err.code, err.detail)
			return
		}

		existing, ok := s.roles[name]
		if !ok {
			writeProblem(w, http.StatusNotFound, "not_found", "role not found")
			return
		}
		if existing.Builtin {
			writeProblem(w, http.StatusConflict, "role_builtin", "a built-in role ships with the release and cannot be changed; create a custom role instead")
			return
		}
		if body.ExpectedVersion != existing.Version {
			writeProblem(w, http.StatusConflict, "version_conflict", fmt.Sprintf("expectedVersion %d does not match current version %d", body.ExpectedVersion, existing.Version))
			return
		}

		scopes := slices.Clone(body.Scopes)
		slices.Sort(scopes)
		updated := platformapi.Role{
			Name:        existing.Name,
			Kind:        existing.Kind,
			Builtin:     false,
			Label:       body.Label,
			Description: body.Description,
			Scopes:      scopes,
			Version:     existing.Version + 1,
		}
		s.roles[name] = updated
		writeJSON(w, http.StatusOK, updated)
	})

	mux.HandleFunc("DELETE /v1/roles/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !checkNoTenant(w, r) {
			return
		}
		name := r.PathValue("name")
		reason := r.URL.Query().Get("reason")

		s.mu.Lock()
		defer s.mu.Unlock()

		s.deleteCalls = append(s.deleteCalls, struct {
			name   string
			reason string
		}{name: name, reason: reason})

		if s.nextDeleteErr != nil {
			err := s.nextDeleteErr
			s.nextDeleteErr = nil
			writeProblem(w, err.status, err.code, err.detail)
			return
		}

		existing, ok := s.roles[name]
		if !ok {
			writeProblem(w, http.StatusNotFound, "not_found", "role not found")
			return
		}
		if existing.Builtin {
			writeProblem(w, http.StatusConflict, "role_builtin", "a built-in role ships with the release and cannot be changed; create a custom role instead")
			return
		}
		if s.roleInUse[name] {
			writeProblem(w, http.StatusConflict, "role_in_use", "the role is still assigned 2 time(s) and named by 1 open invitation(s)")
			return
		}

		delete(s.roles, name)
		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

func TestRoleResource_CRUDAndImport(t *testing.T) {
	t.Parallel()

	const defaultTenantID = "33333333-3333-3333-3333-333333333333"
	store := newMockRoleStore()
	_, providerCfg := mockPlatformServerWithTenant(t, store.handler(), defaultTenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			// Create with description, scopes, and resource-level audit_reason.
			{
				Config: providerCfg + `
resource "optimi_role" "analyst" {
  name         = "analytics-operator"
  kind         = "customer"
  label        = "Analytics Operator"
  description  = "Operates analytics dashboards and exports."
  scopes       = ["analytics:logs:read", "analytics:export:read"]
  audit_reason = "Create analytics-operator role for Q4"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.analyst", "name", "analytics-operator"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "label", "Analytics Operator"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "description", "Operates analytics dashboards and exports."),
					resource.TestCheckResourceAttr("optimi_role.analyst", "audit_reason", "Create analytics-operator role for Q4"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "version", "1"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "builtin", "false"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "scopes.#", "2"),
					resource.TestCheckTypeSetElemAttr("optimi_role.analyst", "scopes.*", "analytics:export:read"),
					resource.TestCheckTypeSetElemAttr("optimi_role.analyst", "scopes.*", "analytics:logs:read"),
				),
			},
			// Update label, clear description (omitted -> defaults to "" and MUST still be sent in PUT JSON),
			// change scopes, and update audit_reason.
			{
				Config: providerCfg + `
resource "optimi_role" "analyst" {
  name         = "analytics-operator"
  kind         = "customer"
  label        = "Analytics Lead"
  scopes       = ["analytics:logs:read", "analytics:export:read", "analytics:annotations:read"]
  audit_reason = "Update analytics-operator scopes and clear description"
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.analyst", "name", "analytics-operator"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "label", "Analytics Lead"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "description", ""),
					resource.TestCheckResourceAttr("optimi_role.analyst", "audit_reason", "Update analytics-operator scopes and clear description"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "version", "2"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "builtin", "false"),
					resource.TestCheckResourceAttr("optimi_role.analyst", "scopes.#", "3"),
					resource.TestCheckTypeSetElemAttr("optimi_role.analyst", "scopes.*", "analytics:annotations:read"),
					resource.TestCheckTypeSetElemAttr("optimi_role.analyst", "scopes.*", "analytics:export:read"),
					resource.TestCheckTypeSetElemAttr("optimi_role.analyst", "scopes.*", "analytics:logs:read"),
				),
			},
			// ImportState by role name.
			{
				ResourceName:                         "optimi_role.analyst",
				ImportState:                          true,
				ImportStateId:                        "analytics-operator",
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "name",
				ImportStateVerifyIgnore:              []string{"audit_reason"},
			},
		},
	})

	store.mu.Lock()
	defer store.mu.Unlock()

	if store.sawTenantHdr {
		t.Fatalf("role endpoints must never send %s header even when provider tenant_id is configured", client.TenantHeader)
	}
	if len(store.createCalls) != 1 {
		t.Fatalf("createCalls = %d, want 1", len(store.createCalls))
	}
	if store.createCalls[0].Reason != "Create analytics-operator role for Q4" {
		t.Errorf("create reason = %q", store.createCalls[0].Reason)
	}
	wantCreateScopes := []string{"analytics:export:read", "analytics:logs:read"}
	if !reflect.DeepEqual(store.createCalls[0].Scopes, wantCreateScopes) {
		t.Errorf("create scopes = %v, want sorted %v", store.createCalls[0].Scopes, wantCreateScopes)
	}

	if len(store.putCalls) != 1 || len(store.putRawJSON) != 1 {
		t.Fatalf("putCalls = %d, want 1", len(store.putCalls))
	}
	if store.putCalls[0].ExpectedVersion != 1 {
		t.Errorf("PUT expectedVersion = %d, want 1", store.putCalls[0].ExpectedVersion)
	}
	if store.putCalls[0].Reason != "Update analytics-operator scopes and clear description" {
		t.Errorf("PUT reason = %q", store.putCalls[0].Reason)
	}
	rawDesc, hasDesc := store.putRawJSON[0]["description"]
	if !hasDesc || rawDesc != "" {
		t.Errorf("PUT raw JSON description = (%v, present=%v), want (\"\", present=true)", rawDesc, hasDesc)
	}
	wantPutScopes := []string{"analytics:annotations:read", "analytics:export:read", "analytics:logs:read"}
	if !reflect.DeepEqual(store.putCalls[0].Scopes, wantPutScopes) {
		t.Errorf("PUT scopes = %v, want sorted %v", store.putCalls[0].Scopes, wantPutScopes)
	}

	if len(store.deleteCalls) != 1 {
		t.Fatalf("deleteCalls = %d, want 1", len(store.deleteCalls))
	}
	if store.deleteCalls[0].name != "analytics-operator" {
		t.Errorf("DELETE name = %q, want analytics-operator", store.deleteCalls[0].name)
	}
	if store.deleteCalls[0].reason != "Update analytics-operator scopes and clear description" {
		t.Errorf("DELETE reason = %q", store.deleteCalls[0].reason)
	}
}

func TestRoleResource_DriftRemovalReCreatesOnPlan(t *testing.T) {
	t.Parallel()

	store := newMockRoleStore()
	_, providerCfg := mockPlatformServer(t, store.handler())

	cfg := providerCfg + `
resource "optimi_role" "drift" {
  name   = "drift-role"
  kind   = "customer"
  label  = "Drift Role"
  scopes = ["analytics:logs:read"]
}
`

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.drift", "name", "drift-role"),
					resource.TestCheckResourceAttr("optimi_role.drift", "version", "1"),
				),
			},
			// Delete out-of-band; refresh removes it from state and plans recreation.
			{
				PreConfig: func() {
					store.mu.Lock()
					delete(store.roles, "drift-role")
					store.mu.Unlock()
				},
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			// Applying recreates the role cleanly.
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.drift", "name", "drift-role"),
					resource.TestCheckResourceAttr("optimi_role.drift", "version", "1"),
				),
			},
		},
	})

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.createCalls) != 2 {
		t.Fatalf("createCalls = %d, want 2 (initial create + recreate after drift)", len(store.createCalls))
	}
	// Verify provider default audit_reason was sent when resource audit_reason is unset.
	if store.createCalls[0].Reason != DefaultAuditReason {
		t.Errorf("create reason = %q, want %q", store.createCalls[0].Reason, DefaultAuditReason)
	}
}

func TestRoleResource_DeleteIgnores404(t *testing.T) {
	t.Parallel()

	store := newMockRoleStore()
	_, providerCfg := mockPlatformServer(t, store.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_role" "vanished" {
  name   = "vanished-role"
  kind   = "customer"
  label  = "Vanished Role"
  scopes = ["analytics:logs:read"]
}
`,
				Check: resource.TestCheckResourceAttr("optimi_role.vanished", "name", "vanished-role"),
			},
			// Simulate the role disappearing right as DELETE runs (by injecting a 404 on DELETE).
			{
				PreConfig: func() {
					store.mu.Lock()
					store.nextDeleteErr = &mockProblem{
						status: http.StatusNotFound,
						code:   "not_found",
						detail: "role not found",
					}
					store.mu.Unlock()
				},
				Config: providerCfg,
			},
		},
	})

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.deleteCalls) != 1 || store.deleteCalls[0].name != "vanished-role" {
		t.Fatalf("expected 1 DELETE call for vanished-role, got %+v", store.deleteCalls)
	}
}

func TestRoleResource_ConflictAndScopeErrors(t *testing.T) {
	t.Parallel()

	t.Run("409 version_conflict on update", func(t *testing.T) {
		t.Parallel()
		store := newMockRoleStore()
		_, providerCfg := mockPlatformServer(t, store.handler())

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: providerCfg + `
resource "optimi_role" "conflict" {
  name   = "conflict-role"
  kind   = "customer"
  label  = "Initial"
  scopes = ["analytics:logs:read"]
}
`,
					Check: resource.TestCheckResourceAttr("optimi_role.conflict", "version", "1"),
				},
				{
					PreConfig: func() {
						store.mu.Lock()
						store.nextPutErr = &mockProblem{
							status: http.StatusConflict,
							code:   "version_conflict",
							detail: "this role changed since you opened it; reload and try again",
						}
						store.mu.Unlock()
					},
					Config: providerCfg + `
resource "optimi_role" "conflict" {
  name   = "conflict-role"
  kind   = "customer"
  label  = "Updated"
  scopes = ["analytics:logs:read"]
}
`,
					ExpectError: regexp.MustCompile(`(?s)HTTP 409 \(version_conflict\):.*Refresh\s+state`),
				},
			},
		})
	})

	t.Run("409 role_builtin on update and delete", func(t *testing.T) {
		t.Parallel()
		store := newMockRoleStore()
		_, providerCfg := mockPlatformServer(t, store.handler())

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: providerCfg + `
resource "optimi_role" "builtin_test" {
  name   = "custom-role"
  kind   = "customer"
  label  = "Custom"
  scopes = ["analytics:logs:read"]
}
`,
				},
				{
					PreConfig: func() {
						store.mu.Lock()
						store.nextPutErr = &mockProblem{
							status: http.StatusConflict,
							code:   "role_builtin",
							detail: "a built-in role ships with the release and cannot be changed",
						}
						store.mu.Unlock()
					},
					Config: providerCfg + `
resource "optimi_role" "builtin_test" {
  name   = "custom-role"
  kind   = "customer"
  label  = "Custom Renamed"
  scopes = ["analytics:logs:read"]
}
`,
					ExpectError: regexp.MustCompile(`(?s)HTTP 409 \(role_builtin\):.*read-only`),
				},
				{
					PreConfig: func() {
						store.mu.Lock()
						store.nextDeleteErr = &mockProblem{
							status: http.StatusConflict,
							code:   "role_builtin",
							detail: "a built-in role ships with the release and cannot be changed",
						}
						store.mu.Unlock()
					},
					Config:      providerCfg,
					ExpectError: regexp.MustCompile(`(?s)HTTP 409 \(role_builtin\):.*read-only`),
				},
				{
					Config: providerCfg,
				},
			},
		})
	})

	t.Run("409 role_in_use on delete", func(t *testing.T) {
		t.Parallel()
		store := newMockRoleStore()
		_, providerCfg := mockPlatformServer(t, store.handler())

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					Config: providerCfg + `
resource "optimi_role" "in_use" {
  name   = "in-use-role"
  kind   = "customer"
  label  = "In Use"
  scopes = ["analytics:logs:read"]
}
`,
				},
				// Removing the resource fails with 409 role_in_use.
				{
					PreConfig: func() {
						store.mu.Lock()
						store.roleInUse["in-use-role"] = true
						store.mu.Unlock()
					},
					Config:      providerCfg,
					ExpectError: regexp.MustCompile(`(?s)HTTP 409 \(role_in_use\):.*still\s+assigned`),
				},
				// Once assignments/invitations are cleared, destroy succeeds cleanly.
				{
					PreConfig: func() {
						store.mu.Lock()
						delete(store.roleInUse, "in-use-role")
						store.mu.Unlock()
					},
					Config: providerCfg,
				},
			},
		})
	})

	t.Run("400 invalid_scope and 403 scope_not_grantable", func(t *testing.T) {
		t.Parallel()
		store := newMockRoleStore()
		_, providerCfg := mockPlatformServer(t, store.handler())

		resource.UnitTest(t, resource.TestCase{
			ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
			Steps: []resource.TestStep{
				{
					PreConfig: func() {
						store.mu.Lock()
						store.nextCreateErr = &mockProblem{
							status: http.StatusBadRequest,
							code:   "invalid_scope",
							detail: "scope platform:admin:access is staff-only: a customer role cannot hold it",
						}
						store.mu.Unlock()
					},
					Config: providerCfg + `
resource "optimi_role" "bad_scope" {
  name   = "bad-scope-role"
  kind   = "customer"
  label  = "Bad Scope"
  scopes = ["platform:admin:access"]
}
`,
					ExpectError: regexp.MustCompile(`(?s)HTTP 400 \(invalid_scope\):.*staff-only`),
				},
				{
					PreConfig: func() {
						store.mu.Lock()
						store.nextCreateErr = &mockProblem{
							status: http.StatusForbidden,
							code:   "scope_not_grantable",
							detail: "you can add only scopes you hold yourself: billing:invoice:read",
						}
						store.mu.Unlock()
					},
					Config: providerCfg + `
resource "optimi_role" "not_grantable" {
  name   = "not-grantable-role"
  kind   = "staff"
  label  = "Not Grantable"
  scopes = ["billing:invoice:read"]
}
`,
					ExpectError: regexp.MustCompile(`(?s)HTTP 403 \(scope_not_grantable\):.*billing:invoice:read`),
				},
			},
		})
	})
}

func TestRoleResource_ImmutableAttributesForceReplace(t *testing.T) {
	t.Parallel()

	store := newMockRoleStore()
	_, providerCfg := mockPlatformServer(t, store.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_role" "immutable" {
  name   = "immutable-role"
  kind   = "customer"
  label  = "Immutable Role"
  scopes = ["analytics:logs:read"]
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.immutable", "name", "immutable-role"),
					resource.TestCheckResourceAttr("optimi_role.immutable", "kind", "customer"),
					resource.TestCheckResourceAttr("optimi_role.immutable", "version", "1"),
				),
			},
			// Changing kind must replace (delete + create, not PUT).
			{
				Config: providerCfg + `
resource "optimi_role" "immutable" {
  name   = "immutable-role"
  kind   = "staff"
  label  = "Immutable Role"
  scopes = ["analytics:logs:read"]
}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_role.immutable", "name", "immutable-role"),
					resource.TestCheckResourceAttr("optimi_role.immutable", "kind", "staff"),
					resource.TestCheckResourceAttr("optimi_role.immutable", "version", "1"),
				),
			},
		},
	})

	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.putCalls) != 0 {
		t.Fatalf("expected 0 PUT calls when replacing immutable kind, got %d", len(store.putCalls))
	}
	if len(store.createCalls) != 2 {
		t.Fatalf("expected 2 POST calls (initial + replacement), got %d", len(store.createCalls))
	}
	if len(store.deleteCalls) != 2 {
		t.Fatalf("expected 2 DELETE calls (replacement + final destroy), got %d", len(store.deleteCalls))
	}
}

func TestRoleResource_SchemaValidation(t *testing.T) {
	t.Parallel()

	store := newMockRoleStore()
	_, providerCfg := mockPlatformServer(t, store.handler())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
resource "optimi_role" "bad_name" {
  name   = "Invalid_Name"
  kind   = "customer"
  label  = "Bad Name"
  scopes = ["analytics:logs:read"]
}
`,
				ExpectError: regexp.MustCompile(`Invalid Role Name`),
			},
			{
				Config: providerCfg + `
resource "optimi_role" "bad_kind" {
  name   = "good-name"
  kind   = "unknown"
  label  = "Bad Kind"
  scopes = ["analytics:logs:read"]
}
`,
				ExpectError: regexp.MustCompile(`Invalid Role Kind`),
			},
			{
				Config: providerCfg + `
resource "optimi_role" "empty_scopes" {
  name   = "good-name"
  kind   = "customer"
  label  = "Empty Scopes"
  scopes = []
}
`,
				ExpectError: regexp.MustCompile(`Invalid Set Size`),
			},
			{
				Config: providerCfg + `
resource "optimi_role" "short_reason" {
  name         = "good-name"
  kind         = "customer"
  label        = "Short Reason"
  scopes       = ["analytics:logs:read"]
  audit_reason = "no"
}
`,
				ExpectError: regexp.MustCompile(`Invalid Audit Reason`),
			},
		},
	})
}
