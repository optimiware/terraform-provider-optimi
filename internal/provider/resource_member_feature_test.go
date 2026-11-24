package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

type memberFeatureMockServer struct {
	mu                      sync.Mutex
	members                 map[string]map[string]platformapi.MemberFeature // tenant/member -> featureKey -> MemberFeature
	getCalls                int
	putCalls                int
	lastPutAccess           map[string]platformapi.FeatureAccess
	missingTenantHeader     bool
	missingIdempotencyKey   bool
	failNextPutSelf         bool
	failNextPutNotGrantable bool
}

func newMemberFeatureMockServer() *memberFeatureMockServer {
	return &memberFeatureMockServer{
		members:       make(map[string]map[string]platformapi.MemberFeature),
		lastPutAccess: make(map[string]platformapi.FeatureAccess),
	}
}

func (m *memberFeatureMockServer) seedMember(tenantID, memberID string, features map[string]platformapi.MemberFeature) {
	m.mu.Lock()
	defer m.mu.Unlock()
	copied := make(map[string]platformapi.MemberFeature, len(features))
	for k, v := range features {
		copied[k] = v
	}
	m.members[tenantID+"/"+memberID] = copied
}

func (m *memberFeatureMockServer) removeMember(tenantID, memberID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.members, tenantID+"/"+memberID)
}

func (m *memberFeatureMockServer) removeFeature(tenantID, memberID, featureKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if feats, ok := m.members[tenantID+"/"+memberID]; ok {
		delete(feats, featureKey)
	}
}

func (m *memberFeatureMockServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/members/{memberId}/features", m.handleGetFeatures)
	mux.HandleFunc("PUT /v1/members/{memberId}/features/{feature}", m.handlePutFeature)
	return mux
}

func (m *memberFeatureMockServer) checkHeaders(w http.ResponseWriter, r *http.Request, requireIdempotency bool) (string, bool) {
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

func (m *memberFeatureMockServer) featureListLocked(memberID string, feats map[string]platformapi.MemberFeature) platformapi.MemberFeatureAccess {
	out := platformapi.MemberFeatureAccess{
		Editable: true,
		MemberId: memberID,
		Features: make([]platformapi.MemberFeature, 0, len(feats)),
	}
	for _, f := range feats {
		out.Features = append(out.Features, f)
	}
	return out
}

func (m *memberFeatureMockServer) handleGetFeatures(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, false)
	if !ok {
		return
	}

	m.getCalls++
	memberID := r.PathValue("memberId")
	feats, exists := m.members[tenant+"/"+memberID]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	writeJSON(w, http.StatusOK, m.featureListLocked(memberID, feats))
}

func (m *memberFeatureMockServer) handlePutFeature(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tenant, ok := m.checkHeaders(w, r, true)
	if !ok {
		return
	}

	if m.failNextPutSelf {
		m.failNextPutSelf = false
		writeProblem(w, http.StatusForbidden, "cannot_modify_self", "you cannot change your own feature access")
		return
	}
	if m.failNextPutNotGrantable {
		m.failNextPutNotGrantable = false
		writeProblem(w, http.StatusForbidden, "feature_not_grantable", "you can allow only features you can use yourself in this tenant")
		return
	}

	memberID := r.PathValue("memberId")
	featureKey := r.PathValue("feature")
	feats, exists := m.members[tenant+"/"+memberID]
	if !exists {
		writeProblem(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	mf, featureExists := feats[featureKey]
	if !featureExists {
		writeProblem(w, http.StatusNotFound, "unknown_feature", "unknown feature")
		return
	}

	var body platformapi.PutMemberFeatureRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	m.putCalls++
	m.lastPutAccess[tenant+"/"+memberID+"/"+featureKey] = body.Access

	mf.Access = body.Access
	switch body.Access {
	case platformapi.FeatureAccessAllow:
		mf.Effective = mf.InPlan
		if mf.InPlan {
			mf.Reason = platformapi.FeatureReasonAllowedForMember
		} else {
			mf.Reason = platformapi.FeatureReasonNotInPlan
		}
	case platformapi.FeatureAccessDeny:
		mf.Effective = false
		mf.Reason = platformapi.FeatureReasonDeniedForMember
	case platformapi.FeatureAccessInherit:
		mf.Effective = mf.InPlan && mf.RoleDefault
		switch {
		case !mf.InPlan:
			mf.Reason = platformapi.FeatureReasonNotInPlan
		case mf.RoleDefault:
			mf.Reason = platformapi.FeatureReasonGrantedByRole
		default:
			mf.Reason = platformapi.FeatureReasonNotInRole
		}
	}
	feats[featureKey] = mf

	writeJSON(w, http.StatusOK, m.featureListLocked(memberID, feats))
}

func TestMemberFeatureResourceCRUDImportAndResetOnDestroy(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "22222222-2222-2222-2222-222222222222"
	)

	mock := newMemberFeatureMockServer()
	mock.seedMember(tenantID, memberID, map[string]platformapi.MemberFeature{
		"purge": {
			Key:         "purge",
			Label:       "Cache Purge",
			Description: "Trigger CDN purges",
			Access:      platformapi.FeatureAccessInherit,
			CanAllow:    true,
			InPlan:      true,
			RoleDefault: false,
			Effective:   false,
			Reason:      platformapi.FeatureReasonNotInRole,
		},
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				// Step 1: Create override access = "allow".
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "purge" {
  member_id = %q
  feature   = "purge"
  access    = "allow"
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "id", tenantID+"/"+memberID+"/purge"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "tenant_id", tenantID),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "member_id", memberID),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "feature", "purge"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "access", "allow"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "effective", "true"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "reason", "allowed_for_member"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "in_plan", "true"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "role_default", "false"),
				),
			},
			{
				// Step 2: ImportState with composite <tenant_id>/<member_id>/<feature>.
				ResourceName:      "optimi_member_feature.purge",
				ImportState:       true,
				ImportStateId:     tenantID + "/" + memberID + "/purge",
				ImportStateVerify: true,
			},
			{
				// Step 3: Update to access = "inherit".
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "purge" {
  member_id = %q
  feature   = "purge"
  access    = "inherit"
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "access", "inherit"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "effective", "false"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "reason", "not_in_role"),
				),
			},
			{
				// Step 4: Update to access = "deny" so final destroy proves reset back to "inherit".
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "purge" {
  member_id = %q
  feature   = "purge"
  access    = "deny"
}
`, memberID),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "access", "deny"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "effective", "false"),
					resource.TestCheckResourceAttr("optimi_member_feature.purge", "reason", "denied_for_member"),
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
		t.Fatal("expected Idempotency-Key on every PUT")
	}
	if got := mock.lastPutAccess[tenantID+"/"+memberID+"/purge"]; got != platformapi.FeatureAccessInherit {
		t.Fatalf("final access after destroy = %q, want %q", got, platformapi.FeatureAccessInherit)
	}
	if mock.putCalls != 4 {
		t.Fatalf("putCalls = %d, want 4 (create allow, update inherit, update deny, destroy inherit)", mock.putCalls)
	}
}

func TestMemberFeatureResourceDriftRemovalAndErrors(t *testing.T) {
	t.Parallel()

	const (
		tenantID = "11111111-1111-1111-1111-111111111111"
		memberID = "44444444-4444-4444-4444-444444444444"
	)

	seedFeatures := func() map[string]platformapi.MemberFeature {
		return map[string]platformapi.MemberFeature{
			"spider": {
				Key:         "spider",
				Label:       "SEO Spider",
				Description: "Crawl hostnames",
				Access:      platformapi.FeatureAccessInherit,
				CanAllow:    true,
				InPlan:      true,
				RoleDefault: false,
				Effective:   false,
				Reason:      platformapi.FeatureReasonNotInRole,
			},
		}
	}

	mock := newMemberFeatureMockServer()
	mock.seedMember(tenantID, memberID, seedFeatures())

	_, providerCfg := mockPlatformServerWithTenant(t, mock.handler(), tenantID)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				// Schema validation rejects unsupported access values.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "bad_access" {
  member_id = %q
  feature   = "spider"
  access    = "grant"
}
`, memberID),
				ExpectError: regexp.MustCompile(`Invalid Attribute Value`),
			},
			{
				// 403 cannot_modify_self surfaced cleanly.
				PreConfig: func() {
					mock.mu.Lock()
					mock.failNextPutSelf = true
					mock.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "spider" {
  member_id = %q
  feature   = "spider"
  access    = "allow"
}
`, memberID),
				ExpectError: regexp.MustCompile(`HTTP 403 \(cannot_modify_self\)`),
			},
			{
				// 403 feature_not_grantable surfaced cleanly.
				PreConfig: func() {
					mock.mu.Lock()
					mock.failNextPutNotGrantable = true
					mock.mu.Unlock()
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "spider" {
  member_id = %q
  feature   = "spider"
  access    = "allow"
}
`, memberID),
				ExpectError: regexp.MustCompile(`HTTP 403 \(feature_not_grantable\)`),
			},
			{
				// 404 unknown_feature surfaced cleanly.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "unknown" {
  member_id = %q
  feature   = "nonexistent_feature"
  access    = "allow"
}
`, memberID),
				ExpectError: regexp.MustCompile(`HTTP 404 \(unknown_feature\)`),
			},
			{
				// Create succeeds cleanly.
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "spider" {
  member_id = %q
  feature   = "spider"
  access    = "allow"
}
`, memberID),
			},
			{
				// Invalid import ID rejected.
				ResourceName:  "optimi_member_feature.spider",
				ImportState:   true,
				ImportStateId: "bad-import-id",
				ExpectError:   regexp.MustCompile(`Invalid Import ID`),
			},
			{
				// Feature absent from GET /v1/members/{memberId}/features removes from state.
				PreConfig: func() {
					mock.removeFeature(tenantID, memberID, "spider")
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "spider" {
  member_id = %q
  feature   = "spider"
  access    = "allow"
}
`, memberID),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Member 404 on Read removes from state.
				PreConfig: func() {
					mock.removeMember(tenantID, memberID)
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "spider" {
  member_id = %q
  feature   = "spider"
  access    = "allow"
}
`, memberID),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				// Re-seed so final destroy succeeds cleanly.
				PreConfig: func() {
					mock.seedMember(tenantID, memberID, seedFeatures())
				},
				Config: providerCfg + fmt.Sprintf(`
resource "optimi_member_feature" "spider" {
  member_id = %q
  feature   = "spider"
  access    = "allow"
}
`, memberID),
			},
		},
	})
}
