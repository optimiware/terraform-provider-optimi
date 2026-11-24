package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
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
