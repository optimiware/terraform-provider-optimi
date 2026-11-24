package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

func TestParseEndpoint(t *testing.T) {
	t.Parallel()

	valid := []struct {
		raw  string
		want string
	}{
		{raw: "https://my.optimi.com", want: "https://my.optimi.com"},
		{raw: "https://my.optimi.com/", want: "https://my.optimi.com"},
		{raw: "http://localhost:18080", want: "http://localhost:18080"},
		{raw: "http://127.0.0.1:18080/", want: "http://127.0.0.1:18080"},
		{raw: "http://[::1]:18080", want: "http://[::1]:18080"},
	}
	for _, tc := range valid {
		got, err := ParseEndpoint(tc.raw)
		if err != nil {
			t.Errorf("ParseEndpoint(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if got.String() != tc.want {
			t.Errorf("ParseEndpoint(%q) = %q, want %q", tc.raw, got.String(), tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"http://my.optimi.com",
		"ftp://my.optimi.com",
		"https://my.optimi.com/v1",
		"https://my.optimi.com?foo=bar",
		"https://my.optimi.com#frag",
		"https://user:pass@my.optimi.com",
		"not-a-url",
	}
	for _, raw := range invalid {
		if _, err := ParseEndpoint(raw); err == nil {
			t.Errorf("ParseEndpoint(%q) expected error, got nil", raw)
		}
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()

	c, err := New(Config{
		Endpoint: "https://my.optimi.com",
		Token:    "test-token",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	q := url.Values{}
	q.Set("status", "all")

	got, err := c.Resolve("/tenants", q)
	if err != nil {
		t.Fatalf("Resolve(/tenants) error = %v", err)
	}
	if want := "https://my.optimi.com/v1/tenants?status=all"; got.String() != want {
		t.Errorf("Resolve(/tenants) = %q, want %q", got.String(), want)
	}

	gotV1, err := c.Resolve("/v1/roles/custom-role", nil)
	if err != nil {
		t.Fatalf("Resolve(/v1/roles/custom-role) error = %v", err)
	}
	if want := "https://my.optimi.com/v1/roles/custom-role"; gotV1.String() != want {
		t.Errorf("Resolve(/v1/roles/custom-role) = %q, want %q", gotV1.String(), want)
	}

	badPaths := []string{
		"tenants",
		"//evil.example/v1/tenants",
		"https://evil.example/v1/tenants",
		"/v1/../admin",
		"/v1/./tenants",
	}
	for _, p := range badPaths {
		if _, err := c.Resolve(p, nil); err == nil {
			t.Errorf("Resolve(%q) expected error, got nil", p)
		}
	}
}

func TestDoJSONHeadersAndTenancy(t *testing.T) {
	t.Parallel()

	type reqPayload struct {
		Name string `json:"name"`
	}
	type respPayload struct {
		ID string `json:"id"`
	}

	var gotAuth, gotTenant, gotIdem, gotUA, gotPath string
	var gotBody reqPayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotTenant = r.Header.Get(TenantHeader)
		gotIdem = r.Header.Get(IdempotencyKeyHeader)
		gotUA = r.Header.Get("User-Agent")
		gotPath = r.URL.RequestURI()
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(respPayload{ID: "res-123"})
	}))
	defer srv.Close()

	c, err := New(Config{
		Endpoint:  srv.URL,
		Token:     "secret-bearer",
		UserAgent: "terraform-provider-optimi/0.1.0",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	// Global call must omit X-Optimi-Tenant.
	var out respPayload
	err = c.DoJSON(context.Background(), http.MethodPost, "/roles", reqPayload{Name: "auditor"}, &out, nil)
	if err != nil {
		t.Fatalf("DoJSON(global) error = %v", err)
	}
	if gotAuth != "Bearer secret-bearer" {
		t.Errorf("Authorization = %q, want Bearer secret-bearer", gotAuth)
	}
	if gotTenant != "" {
		t.Errorf("global call set %s = %q, want empty", TenantHeader, gotTenant)
	}
	if gotUA != "terraform-provider-optimi/0.1.0" {
		t.Errorf("User-Agent = %q", gotUA)
	}
	if gotPath != "/v1/roles" {
		t.Errorf("path = %q, want /v1/roles", gotPath)
	}
	if gotBody.Name != "auditor" || out.ID != "res-123" {
		t.Errorf("unexpected payload roundtrip: req=%+v resp=%+v", gotBody, out)
	}

	// Tenant-scoped call must send X-Optimi-Tenant and Idempotency-Key.
	err = c.DoJSON(context.Background(), http.MethodPost, "/invitations", reqPayload{Name: "invite"}, &out, &RequestOptions{
		TenantID:       "11111111-1111-1111-1111-111111111111",
		IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatalf("DoJSON(tenant) error = %v", err)
	}
	if gotTenant != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("%s = %q, want tenant UUID", TenantHeader, gotTenant)
	}
	if gotIdem != "idem-1" {
		t.Errorf("%s = %q, want idem-1", IdempotencyKeyHeader, gotIdem)
	}
}

func TestDoJSONDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://attacker.example/steal", http.StatusFound)
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, Token: "secret-bearer"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	err = c.DoJSON(context.Background(), http.MethodGet, "/me", nil, nil, nil)
	if err == nil {
		t.Fatal("expected redirect error, got nil")
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.StatusCode != http.StatusFound {
		t.Fatalf("expected APIError with status 302, got %T (%v)", err, err)
	}
}

func TestDoJSONErrors(t *testing.T) {
	t.Parallel()

	t.Run("problem+json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"type":"about:blank","title":"Conflict","status":409,"code":"version_conflict","detail":"role changed"}`))
		}))
		defer srv.Close()

		c, err := New(Config{Endpoint: srv.URL, Token: "tok"})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		err = c.DoJSON(context.Background(), http.MethodPut, "/roles/custom", map[string]any{}, nil, nil)
		if !IsConflict(err) || !IsVersionConflict(err) || !HasCode(err, "version_conflict") {
			t.Fatalf("unexpected error classification: %v", err)
		}
	})

	t.Run("plain text 404", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		}))
		defer srv.Close()

		c, err := New(Config{Endpoint: srv.URL, Token: "tok"})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		err = c.DoJSON(context.Background(), http.MethodGet, "/tenants/missing", nil, nil, nil)
		if !IsNotFound(err) {
			t.Fatalf("expected IsNotFound, got %v", err)
		}
	})
}

func TestAPIListRoles(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath, gotAuth, gotAccept, gotUA, gotTenant string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.RequestURI()
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		gotUA = r.Header.Get("User-Agent")
		gotTenant = r.Header.Get(TenantHeader)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode([]platformapi.Role{
			{
				Name:        "customer-auditor",
				Kind:        platformapi.RoleKindCustomer,
				Label:       "Customer Auditor",
				Description: "Read-only audit access",
				Scopes:      []string{"tenancy:members:read"},
				Builtin:     false,
				Version:     2,
			},
		})
	}))
	defer srv.Close()

	c, err := New(Config{
		Endpoint:  srv.URL,
		Token:     "secret-bearer",
		UserAgent: "terraform-provider-optimi/0.1.0",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	resp, err := c.API().ListRolesWithResponse(context.Background())
	if err != nil {
		t.Fatalf("ListRolesWithResponse() error = %v", err)
	}
	if err := CheckStatus(resp.StatusCode(), resp.ContentType(), resp.Body); err != nil {
		t.Fatalf("CheckStatus() unexpected error = %v", err)
	}
	if err := CheckResponse(resp.HTTPResponse, resp.Body); err != nil {
		t.Fatalf("CheckResponse() unexpected error = %v", err)
	}

	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}
	if gotPath != "/v1/roles" {
		t.Errorf("path = %q, want /v1/roles", gotPath)
	}
	if gotAuth != "Bearer secret-bearer" {
		t.Errorf("Authorization = %q, want Bearer secret-bearer", gotAuth)
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q, want application/json", gotAccept)
	}
	if gotUA != "terraform-provider-optimi/0.1.0" {
		t.Errorf("User-Agent = %q, want terraform-provider-optimi/0.1.0", gotUA)
	}
	if gotTenant != "" {
		t.Errorf("installation-wide ListRoles sent %s = %q, want empty", TenantHeader, gotTenant)
	}
	if resp.JSON200 == nil || len(*resp.JSON200) != 1 {
		t.Fatalf("JSON200 = %#v, want 1 role", resp.JSON200)
	}
	role := (*resp.JSON200)[0]
	if role.Name != "customer-auditor" || role.Version != 2 || role.Builtin {
		t.Errorf("decoded role = %+v, unexpected fields", role)
	}
}

func TestAPIListMembersWithTenantHeader(t *testing.T) {
	t.Parallel()

	const tenantID = "11111111-1111-1111-1111-111111111111"

	var gotPath, gotTenant, gotAuth string
	var gotQuery url.Values

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.Query()
		gotTenant = r.Header.Get(TenantHeader)
		gotAuth = r.Header.Get("Authorization")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(platformapi.MemberPage{
			Items: []platformapi.Member{
				{
					Id:     "22222222-2222-2222-2222-222222222222",
					UserId: "33333333-3333-3333-3333-333333333333",
					Active: true,
					Roles:  []string{"customer-admin"},
				},
			},
		})
	}))
	defer srv.Close()

	c, err := New(Config{
		Endpoint: srv.URL,
		Token:    "secret-bearer",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	tenant := platformapi.TenantSelection(tenantID)
	limit := platformapi.Limit(50)
	includeStaff := platformapi.IncludeStaff(true)

	resp, err := c.API().ListMembersWithResponse(context.Background(), &platformapi.ListMembersParams{
		XOptimiTenant: &tenant,
		Limit:         &limit,
		IncludeStaff:  &includeStaff,
	})
	if err != nil {
		t.Fatalf("ListMembersWithResponse() error = %v", err)
	}
	if err := CheckStatus(resp.StatusCode(), resp.ContentType(), resp.Body); err != nil {
		t.Fatalf("CheckStatus() unexpected error = %v", err)
	}

	if gotPath != "/v1/members" {
		t.Errorf("path = %q, want /v1/members", gotPath)
	}
	if gotQuery.Get("limit") != "50" || gotQuery.Get("includeStaff") != "true" {
		t.Errorf("query = %v, want limit=50 and includeStaff=true", gotQuery)
	}
	if gotTenant != tenantID {
		t.Errorf("%s = %q, want %q", TenantHeader, gotTenant, tenantID)
	}
	if gotAuth != "Bearer secret-bearer" {
		t.Errorf("Authorization = %q, want Bearer secret-bearer", gotAuth)
	}
	if resp.JSON200 == nil || len(resp.JSON200.Items) != 1 {
		t.Fatalf("JSON200 = %#v, want 1 member", resp.JSON200)
	}
	if resp.JSON200.Items[0].Id != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("member ID = %q", resp.JSON200.Items[0].Id)
	}
}

func TestCheckStatusErrors(t *testing.T) {
	t.Parallel()

	t.Run("2xx returns nil", func(t *testing.T) {
		for _, code := range []int{http.StatusOK, http.StatusCreated, http.StatusNoContent} {
			if err := CheckStatus(code, "application/json", []byte(`{}`)); err != nil {
				t.Errorf("CheckStatus(%d) = %v, want nil", code, err)
			}
		}
	})

	t.Run("nil response returns error", func(t *testing.T) {
		if err := CheckResponse(nil, nil); err == nil {
			t.Fatal("CheckResponse(nil, nil) = nil, want error")
		}
	})

	t.Run("RFC 7807 problem+json via generated client", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"type":"about:blank","title":"Conflict","status":409,"code":"version_conflict","detail":"expected version 1, current is 2"}`))
		}))
		defer srv.Close()

		c, err := New(Config{Endpoint: srv.URL, Token: "tok"})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		resp, err := c.API().ReplaceRoleWithResponse(context.Background(), "custom-role", platformapi.ReplaceRoleJSONRequestBody{
			Label:           "Custom",
			Description:     "",
			Scopes:          []string{"tenancy:members:read"},
			ExpectedVersion: 1,
			Reason:          "test update",
		})
		if err != nil {
			t.Fatalf("ReplaceRoleWithResponse() transport error = %v", err)
		}

		apiErr := CheckStatus(resp.StatusCode(), resp.ContentType(), resp.Body)
		if !IsConflict(apiErr) || !IsVersionConflict(apiErr) || !HasCode(apiErr, "version_conflict") {
			t.Fatalf("unexpected error classification: %v", apiErr)
		}
		typedErr, ok := apiErr.(*APIError)
		if !ok {
			t.Fatalf("expected *APIError, got %T", apiErr)
		}
		if typedErr.Title != "Conflict" || typedErr.Detail != "expected version 1, current is 2" {
			t.Errorf("parsed APIError = %+v", typedErr)
		}
	})

	t.Run("plain-text middleware error via generated client", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "forbidden: tenant selection not allowed", http.StatusForbidden)
		}))
		defer srv.Close()

		c, err := New(Config{Endpoint: srv.URL, Token: "tok"})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}

		resp, err := c.API().ListRolesWithResponse(context.Background())
		if err != nil {
			t.Fatalf("ListRolesWithResponse() transport error = %v", err)
		}

		apiErr := CheckStatus(resp.StatusCode(), resp.ContentType(), resp.Body)
		if apiErr == nil {
			t.Fatal("CheckStatus() = nil, want error")
		}
		typedErr, ok := apiErr.(*APIError)
		if !ok {
			t.Fatalf("expected *APIError, got %T", apiErr)
		}
		if typedErr.StatusCode != http.StatusForbidden || typedErr.Detail != "forbidden: tenant selection not allowed" {
			t.Errorf("parsed plain-text APIError = %+v", typedErr)
		}
	})
}

func TestAPIDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		status := status
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			var targetHits atomic.Int32
			targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				targetHits.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer targetSrv.Close()

			redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, targetSrv.URL+"/steal", status)
			}))
			defer redirectSrv.Close()

			// Even with a custom HTTPClient that tries to follow redirects,
			// Client must enforce http.ErrUseLastResponse.
			customHTTP := &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return nil
				},
			}
			c, err := New(Config{
				Endpoint:   redirectSrv.URL,
				Token:      "secret-bearer",
				HTTPClient: customHTTP,
			})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}

			resp, err := c.API().ListRolesWithResponse(context.Background())
			if err != nil {
				t.Fatalf("ListRolesWithResponse() transport error = %v", err)
			}
			if hits := targetHits.Load(); hits != 0 {
				t.Fatalf("redirect target was called %d time(s); bearer token leaked", hits)
			}
			if resp.StatusCode() != status {
				t.Fatalf("status = %d, want %d", resp.StatusCode(), status)
			}

			apiErr := CheckStatus(resp.StatusCode(), resp.ContentType(), resp.Body)
			typedErr, ok := apiErr.(*APIError)
			if !ok || typedErr.StatusCode != status {
				t.Fatalf("CheckStatus() = %T (%v), want *APIError with status %d", apiErr, apiErr, status)
			}
		})
	}
}
