package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

func TestExtractProviderData(t *testing.T) {
	t.Parallel()

	t.Run("nil providerData returns nil without diagnostics", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		got := extractProviderData(nil, &diags)
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
	})

	t.Run("valid ProviderData returns pointer without diagnostics", func(t *testing.T) {
		t.Parallel()
		want := &ProviderData{DefaultTenantID: "tenant-1", AuditReason: "test reason"}
		var diags diag.Diagnostics
		got := extractProviderData(want, &diags)
		if got != want {
			t.Fatalf("got %p, want %p", got, want)
		}
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
	})

	t.Run("wrong type adds error diagnostic", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		got := extractProviderData("unexpected-string", &diags)
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
		if !diags.HasError() {
			t.Fatal("expected error diagnostic, got none")
		}
		if !strings.Contains(diags[0].Detail(), "string") {
			t.Errorf("expected detail to mention actual type, got %q", diags[0].Detail())
		}
	})

	t.Run("typed nil ProviderData adds error diagnostic", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		var typedNil *ProviderData
		got := extractProviderData(typedNil, &diags)
		if got != nil {
			t.Fatalf("got %v, want nil", got)
		}
		if !diags.HasError() {
			t.Fatal("expected error diagnostic for typed nil *ProviderData")
		}
	})
}

func TestResolveTenantID(t *testing.T) {
	t.Parallel()

	providerData := &ProviderData{DefaultTenantID: "provider-tenant"}
	attrPath := path.Root("tenant_id")

	tests := []struct {
		name     string
		attr     types.String
		data     *ProviderData
		path     path.Path
		want     string
		wantErr  bool
		wantAttr bool
	}{
		{
			name: "explicit attr overrides provider default",
			attr: types.StringValue("resource-tenant"),
			data: providerData,
			path: attrPath,
			want: "resource-tenant",
		},
		{
			name: "explicit attr is trimmed",
			attr: types.StringValue("  resource-tenant  "),
			data: providerData,
			path: attrPath,
			want: "resource-tenant",
		},
		{
			name: "whitespace-only attr falls back to provider default",
			attr: types.StringValue("   "),
			data: providerData,
			path: attrPath,
			want: "provider-tenant",
		},
		{
			name: "null attr falls back to provider default",
			attr: types.StringNull(),
			data: providerData,
			path: attrPath,
			want: "provider-tenant",
		},
		{
			name: "unknown attr falls back to provider default",
			attr: types.StringUnknown(),
			data: providerData,
			path: attrPath,
			want: "provider-tenant",
		},
		{
			name:     "missing both returns attribute error",
			attr:     types.StringNull(),
			data:     &ProviderData{},
			path:     attrPath,
			want:     "",
			wantErr:  true,
			wantAttr: true,
		},
		{
			name:     "missing both with nil data and empty path returns general error",
			attr:     types.StringNull(),
			data:     nil,
			path:     path.Empty(),
			want:     "",
			wantErr:  true,
			wantAttr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var diags diag.Diagnostics
			got := resolveTenantID(tc.attr, tc.data, tc.path, &diags)
			if got != tc.want {
				t.Fatalf("resolveTenantID() = %q, want %q", got, tc.want)
			}
			if diags.HasError() != tc.wantErr {
				t.Fatalf("HasError() = %v, want %v (diags: %v)", diags.HasError(), tc.wantErr, diags)
			}
			if tc.wantErr {
				if !strings.Contains(diags[0].Detail(), EnvTenantID) {
					t.Errorf("error detail %q should reference %s", diags[0].Detail(), EnvTenantID)
				}
				withPath, isPathDiag := diags[0].(diag.DiagnosticWithPath)
				if tc.wantAttr {
					if !isPathDiag || !withPath.Path().Equal(tc.path) {
						t.Errorf("expected attribute diagnostic at %v, got %#v", tc.path, diags[0])
					}
				} else if isPathDiag && len(withPath.Path().Steps()) > 0 {
					t.Errorf("expected general diagnostic without path, got path %v", withPath.Path())
				}
			}
		})
	}
}

func TestResolveOptionalTenantID(t *testing.T) {
	t.Parallel()

	providerData := &ProviderData{DefaultTenantID: "  default-tenant  "}

	if got := resolveOptionalTenantID(types.StringValue("  explicit  "), providerData); got != "explicit" {
		t.Errorf("got %q, want %q", got, "explicit")
	}
	if got := resolveOptionalTenantID(types.StringNull(), providerData); got != "default-tenant" {
		t.Errorf("got %q, want %q", got, "default-tenant")
	}
	if got := resolveOptionalTenantID(types.StringUnknown(), providerData); got != "default-tenant" {
		t.Errorf("got %q, want %q", got, "default-tenant")
	}
	if got := resolveOptionalTenantID(types.StringValue("   "), nil); got != "" {
		t.Errorf("got %q, want empty", got)
	}
	if got := resolveOptionalTenantID(types.StringNull(), nil); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestResolveAuditReason(t *testing.T) {
	t.Parallel()

	attrPath := path.Root("audit_reason")
	threeUTF8 := "日本語"                          // 3 runes, 9 bytes
	twoUTF8 := "日本"                             // 2 runes, 6 bytes
	fiveHundredUTF8 := strings.Repeat("é", 500) // 500 runes, 1000 bytes
	fiveHundredOne := strings.Repeat("a", 501)  // 501 runes

	tests := []struct {
		name    string
		attr    types.String
		data    *ProviderData
		path    path.Path
		want    string
		wantErr bool
	}{
		{
			name: "explicit attr overrides provider default",
			attr: types.StringValue("  resource update reason  "),
			data: &ProviderData{AuditReason: "provider reason"},
			path: attrPath,
			want: "resource update reason",
		},
		{
			name: "null attr falls back to provider default",
			attr: types.StringNull(),
			data: &ProviderData{AuditReason: "provider reason"},
			path: attrPath,
			want: "provider reason",
		},
		{
			name: "unknown attr falls back to provider default",
			attr: types.StringUnknown(),
			data: &ProviderData{AuditReason: "provider reason"},
			path: attrPath,
			want: "provider reason",
		},
		{
			name: "empty provider default falls back to DefaultAuditReason",
			attr: types.StringValue("   "),
			data: &ProviderData{},
			path: attrPath,
			want: DefaultAuditReason,
		},
		{
			name: "nil provider data falls back to DefaultAuditReason",
			attr: types.StringNull(),
			data: nil,
			path: attrPath,
			want: DefaultAuditReason,
		},
		{
			name: "exact 3-rune UTF-8 boundary accepted",
			attr: types.StringValue(threeUTF8),
			data: nil,
			path: attrPath,
			want: threeUTF8,
		},
		{
			name: "exact 500-rune UTF-8 boundary accepted",
			attr: types.StringValue(fiveHundredUTF8),
			data: nil,
			path: attrPath,
			want: fiveHundredUTF8,
		},
		{
			name:    "2-rune UTF-8 rejected",
			attr:    types.StringValue(twoUTF8),
			data:    nil,
			path:    attrPath,
			want:    "",
			wantErr: true,
		},
		{
			name:    "501-rune rejected",
			attr:    types.StringValue(fiveHundredOne),
			data:    nil,
			path:    attrPath,
			want:    "",
			wantErr: true,
		},
		{
			name:    "invalid provider default with empty path returns general error",
			attr:    types.StringNull(),
			data:    &ProviderData{AuditReason: "ab"},
			path:    path.Empty(),
			want:    "",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var diags diag.Diagnostics
			got := resolveAuditReason(tc.attr, tc.data, tc.path, &diags)
			if got != tc.want {
				t.Fatalf("resolveAuditReason() = %q, want %q", got, tc.want)
			}
			if diags.HasError() != tc.wantErr {
				t.Fatalf("HasError() = %v, want %v (diags: %v)", diags.HasError(), tc.wantErr, diags)
			}
			if tc.wantErr && len(tc.path.Steps()) > 0 {
				withPath, ok := diags[0].(diag.DiagnosticWithPath)
				if !ok || !withPath.Path().Equal(tc.path) {
					t.Errorf("expected attribute diagnostic at %v, got %#v", tc.path, diags[0])
				}
			}
		})
	}
}

func TestAddAPIErrorDiagnostic(t *testing.T) {
	t.Parallel()

	t.Run("nil error is a no-op", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		addAPIErrorDiagnostic(&diags, "Failed", nil)
		if len(diags) != 0 {
			t.Fatalf("expected 0 diagnostics, got %v", diags)
		}
	})

	t.Run("RFC 7807 APIError includes status, code, and detail verbatim", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		err := &client.APIError{
			StatusCode: http.StatusConflict,
			Title:      "Conflict",
			Code:       "role_in_use",
			Detail:     "role is currently assigned to 2 members",
		}
		addAPIErrorDiagnostic(&diags, "Unable to delete role", err)
		if diags.ErrorsCount() != 1 {
			t.Fatalf("ErrorsCount = %d, want 1", diags.ErrorsCount())
		}
		if diags[0].Summary() != "Unable to delete role" {
			t.Errorf("Summary = %q", diags[0].Summary())
		}
		detail := diags[0].Detail()
		for _, sub := range []string{"409", "role_in_use", "role is currently assigned to 2 members"} {
			if !strings.Contains(detail, sub) {
				t.Errorf("Detail %q missing %q", detail, sub)
			}
		}
	})

	t.Run("plain-text APIError without code falls back cleanly", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		err := &client.APIError{
			StatusCode: http.StatusForbidden,
			RawBody:    "tenant selection header is forbidden on this route",
		}
		addAPIErrorDiagnostic(&diags, "Unable to list roles", err)
		detail := diags[0].Detail()
		if !strings.Contains(detail, "403") || !strings.Contains(detail, "tenant selection header is forbidden on this route") {
			t.Errorf("unexpected Detail: %q", detail)
		}
	})

	t.Run("empty APIError body falls back to HTTP status text", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		err := &client.APIError{
			StatusCode: http.StatusBadGateway,
		}
		addAPIErrorDiagnostic(&diags, "Upstream error", err)
		detail := diags[0].Detail()
		if !strings.Contains(detail, "502") || !strings.Contains(detail, "Bad Gateway") {
			t.Errorf("unexpected Detail: %q", detail)
		}
	})

	t.Run("wrapped version_conflict APIError preserves details and adds conflict guidance", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		apiErr := &client.APIError{
			StatusCode: http.StatusConflict,
			Code:       "version_conflict",
			Detail:     "expectedVersion 2 does not match current version 3",
		}
		addAPIErrorDiagnostic(&diags, "Unable to update role", fmt.Errorf("replace role: %w", apiErr))
		detail := diags[0].Detail()
		for _, sub := range []string{"409", "version_conflict", "expectedVersion 2 does not match current version 3", "Refresh state"} {
			if !strings.Contains(detail, sub) {
				t.Errorf("Detail %q missing %q", detail, sub)
			}
		}
	})

	t.Run("stale_invitation APIError adds conflict guidance", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		apiErr := &client.APIError{
			StatusCode: http.StatusConflict,
			Code:       "stale_invitation",
			Detail:     "expectedGeneration 1 does not match current generation 2",
		}
		addAPIErrorDiagnostic(&diags, "Unable to edit invitation", apiErr)
		detail := diags[0].Detail()
		for _, sub := range []string{"409", "stale_invitation", "current generation 2. Refresh state"} {
			if !strings.Contains(detail, sub) {
				t.Errorf("Detail %q missing %q", detail, sub)
			}
		}
	})

	t.Run("role_builtin APIError adds immutability guidance", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		apiErr := &client.APIError{
			StatusCode: http.StatusConflict,
			Code:       "role_builtin",
			Detail:     "built-in roles cannot be modified",
		}
		addAPIErrorDiagnostic(&diags, "Unable to update role", apiErr)
		detail := diags[0].Detail()
		for _, sub := range []string{"409", "role_builtin", "built-in roles cannot be modified", "read-only"} {
			if !strings.Contains(detail, sub) {
				t.Errorf("Detail %q missing %q", detail, sub)
			}
		}
	})

	t.Run("generic error uses err.Error()", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		addAPIErrorDiagnostic(&diags, "Request failed", errors.New("dial tcp: connection refused"))
		if diags.ErrorsCount() != 1 {
			t.Fatalf("ErrorsCount = %d, want 1", diags.ErrorsCount())
		}
		if diags[0].Detail() != "dial tcp: connection refused" {
			t.Errorf("Detail = %q", diags[0].Detail())
		}
	})
}

func TestStringSetHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("null and unknown sets produce nil slice", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		if got := stringSetToSortedSlice(ctx, types.SetNull(types.StringType), &diags); got != nil {
			t.Errorf("null set -> %v, want nil", got)
		}
		if got := stringSetToSortedSlice(ctx, types.SetUnknown(types.StringType), &diags); got != nil {
			t.Errorf("unknown set -> %v, want nil", got)
		}
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
	})

	t.Run("nil and empty slices produce non-null empty sets", func(t *testing.T) {
		t.Parallel()
		for _, input := range [][]string{nil, {}} {
			var diags diag.Diagnostics
			set := sortedSliceToStringSet(ctx, input, &diags)
			if diags.HasError() {
				t.Fatalf("unexpected diagnostics: %v", diags)
			}
			if set.IsNull() || set.IsUnknown() {
				t.Fatalf("expected non-null known empty set for %#v, got null=%v unknown=%v", input, set.IsNull(), set.IsUnknown())
			}
			if len(set.Elements()) != 0 {
				t.Fatalf("expected 0 elements, got %d", len(set.Elements()))
			}
		}
	})

	t.Run("round-trip sorts deterministically without mutating input", func(t *testing.T) {
		t.Parallel()
		original := []string{"tenancy:members:manage", "billing:customer:read", "platform:admin:access"}
		snapshot := slices.Clone(original)

		var diags diag.Diagnostics
		set := sortedSliceToStringSet(ctx, original, &diags)
		if diags.HasError() {
			t.Fatalf("sortedSliceToStringSet diagnostics: %v", diags)
		}
		if !reflect.DeepEqual(original, snapshot) {
			t.Fatalf("input slice was mutated: got %v, want %v", original, snapshot)
		}

		got := stringSetToSortedSlice(ctx, set, &diags)
		if diags.HasError() {
			t.Fatalf("stringSetToSortedSlice diagnostics: %v", diags)
		}
		want := []string{"billing:customer:read", "platform:admin:access", "tenancy:members:manage"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("duplicate input strings are deduplicated cleanly", func(t *testing.T) {
		t.Parallel()
		original := []string{"b", "a", "b", "c", "a"}
		snapshot := slices.Clone(original)

		var diags diag.Diagnostics
		set := sortedSliceToStringSet(ctx, original, &diags)
		if diags.HasError() {
			t.Fatalf("sortedSliceToStringSet diagnostics: %v", diags)
		}
		if !reflect.DeepEqual(original, snapshot) {
			t.Fatalf("input slice was mutated: got %v, want %v", original, snapshot)
		}
		got := stringSetToSortedSlice(ctx, set, &diags)
		if diags.HasError() {
			t.Fatalf("stringSetToSortedSlice diagnostics: %v", diags)
		}
		want := []string{"a", "b", "c"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("known empty set produces non-nil empty slice", func(t *testing.T) {
		t.Parallel()
		var diags diag.Diagnostics
		emptySet := sortedSliceToStringSet(ctx, []string{}, &diags)
		got := stringSetToSortedSlice(ctx, emptySet, &diags)
		if diags.HasError() {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		if got == nil || len(got) != 0 {
			t.Fatalf("got %#v, want non-nil empty slice", got)
		}
	})
}

func TestCompositeIDHelpers(t *testing.T) {
	t.Parallel()

	t.Run("valid 2-part and 3-part IDs", func(t *testing.T) {
		t.Parallel()
		parts2, err := parseCompositeID("tenant-1/member-2", 2)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !reflect.DeepEqual(parts2, []string{"tenant-1", "member-2"}) {
			t.Fatalf("got %v", parts2)
		}

		parts3, err := parseCompositeID(" tenant-1 / member-2 / customer-admin ", 3)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !reflect.DeepEqual(parts3, []string{"tenant-1", "member-2", "customer-admin"}) {
			t.Fatalf("got %v", parts3)
		}

		if got := formatCompositeID(parts3...); got != "tenant-1/member-2/customer-admin" {
			t.Fatalf("formatCompositeID() = %q", got)
		}
	})

	invalidCases := []struct {
		name  string
		raw   string
		parts int
	}{
		{name: "empty string", raw: "", parts: 2},
		{name: "whitespace string", raw: "   ", parts: 2},
		{name: "too few parts", raw: "tenant-1", parts: 2},
		{name: "too many parts", raw: "a/b/c", parts: 2},
		{name: "empty middle segment", raw: "a//b", parts: 3},
		{name: "leading slash", raw: "/a", parts: 2},
		{name: "trailing slash", raw: "a/", parts: 2},
		{name: "whitespace-only segment", raw: "a/   /b", parts: 3},
		{name: "zero expectedParts", raw: "a/b", parts: 0},
		{name: "negative expectedParts", raw: "a/b", parts: -1},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := parseCompositeID(tc.raw, tc.parts); err == nil {
				t.Fatalf("parseCompositeID(%q, %d) = %v, want error", tc.raw, tc.parts, got)
			}
		})
	}
}

func TestTenantHeader(t *testing.T) {
	t.Parallel()

	if got := tenantHeader(""); got != nil {
		t.Fatalf("tenantHeader(\"\") = %v, want nil", *got)
	}
	if got := tenantHeader("   "); got != nil {
		t.Fatalf("tenantHeader(\"   \") = %v, want nil", *got)
	}
	got := tenantHeader("  11111111-1111-1111-1111-111111111111  ")
	if got == nil || *got != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("tenantHeader() = %v", got)
	}
}

func TestNewIdempotencyKey(t *testing.T) {
	t.Parallel()

	uuidV4Pattern := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := make(map[string]struct{}, 64)
	for range 64 {
		key := newIdempotencyKey()
		if !uuidV4Pattern.MatchString(key) {
			t.Fatalf("newIdempotencyKey() = %q, does not match RFC 4122 v4 UUID format", key)
		}
		if _, dup := seen[key]; dup {
			t.Fatalf("duplicate idempotency key generated: %q", key)
		}
		seen[key] = struct{}{}
	}
}

// testHarnessProvider embeds OptimiProvider and registers a single test-only
// data source so the plugin-testing smoke test exercises provider configuration,
// extractProviderData, resolveTenantID, addAPIErrorDiagnostic, and live HTTP
// calls against mockPlatformServer without registering any production schemas.
type testHarnessProvider struct {
	*OptimiProvider
}

func (p *testHarnessProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		func() datasource.DataSource { return &testPingDataSource{} },
	}
}

type testPingDataSource struct {
	data *ProviderData
}

type testPingModel struct {
	TenantID types.String `tfsdk:"tenant_id"`
	Status   types.String `tfsdk:"status"`
}

func (d *testPingDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_test_ping"
}

func (d *testPingDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = dsschema.Schema{
		Attributes: map[string]dsschema.Attribute{
			"tenant_id": dsschema.StringAttribute{Optional: true},
			"status":    dsschema.StringAttribute{Computed: true},
		},
	}
}

func (d *testPingDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.data = extractProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *testPingDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var state testPingModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	tenantID := resolveTenantID(state.TenantID, d.data, path.Root("tenant_id"), &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	var payload struct {
		Status string `json:"status"`
	}
	err := d.data.Client.DoJSON(ctx, http.MethodGet, "/ping", nil, &payload, &client.RequestOptions{
		TenantID: tenantID,
	})
	if err != nil {
		addAPIErrorDiagnostic(&resp.Diagnostics, "Unable to ping Platform", err)
		return
	}

	state.Status = types.StringValue(payload.Status)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func TestPluginTestingHarnessSmoke(t *testing.T) {
	t.Parallel()

	const wantTenantID = "11111111-1111-1111-1111-111111111111"

	// Verify the shared production factory map initializes cleanly.
	factories := testProtoV6ProviderFactories()
	if _, ok := factories["optimi"]; !ok {
		t.Fatal("testProtoV6ProviderFactories() missing optimi provider")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ping", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		tenant := r.Header.Get(client.TenantHeader)
		if tenant == "forbidden-tenant" {
			writeProblem(w, http.StatusForbidden, "tenant_forbidden", "caller lacks access to requested tenant")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "ok:" + tenant,
		})
	})

	_, providerCfg := mockPlatformServerWithTenant(t, mux, wantTenantID)

	harnessFactories := map[string]func() (tfprotov6.ProviderServer, error){
		"optimi": providerserver.NewProtocol6WithError(&testHarnessProvider{
			OptimiProvider: &OptimiProvider{version: "test"},
		}),
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: harnessFactories,
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_test_ping" "default" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_test_ping.default", "status", "ok:"+wantTenantID),
				),
			},
			{
				Config: providerCfg + `
data "optimi_test_ping" "denied" {
  tenant_id = "forbidden-tenant"
}
`,
				ExpectError: regexp.MustCompile(`HTTP 403 \(tenant_forbidden\): caller lacks access\s+to requested tenant`),
			},
		},
	})
}

func TestTestUtilHelpers(t *testing.T) {
	t.Parallel()

	t.Run("providerConfigHCL omits empty attributes", func(t *testing.T) {
		t.Parallel()
		got := providerConfigHCL("http://127.0.0.1:8080", "tok", "", "")
		if !strings.Contains(got, `endpoint     = "http://127.0.0.1:8080"`) {
			t.Errorf("missing endpoint in %q", got)
		}
		if !strings.Contains(got, `token        = "tok"`) {
			t.Errorf("missing token in %q", got)
		}
		if strings.Contains(got, "tenant_id") || strings.Contains(got, "audit_reason") {
			t.Errorf("unexpected optional attributes in %q", got)
		}

		full := providerConfigHCL("http://127.0.0.1:8080", "tok", "tenant-1", "reason")
		if !strings.Contains(full, `tenant_id    = "tenant-1"`) || !strings.Contains(full, `audit_reason = "reason"`) {
			t.Errorf("missing optional attributes in %q", full)
		}
	})

	t.Run("mockPlatformServer serves JSON and RFC 7807 problems", func(t *testing.T) {
		t.Parallel()
		mux := http.NewServeMux()
		mux.HandleFunc("GET /v1/ok", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"hello": "world"})
		})
		mux.HandleFunc("DELETE /v1/empty", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusNoContent, nil)
		})
		mux.HandleFunc("GET /v1/problem", func(w http.ResponseWriter, _ *http.Request) {
			writeProblem(w, http.StatusConflict, "version_conflict", "stale version")
		})

		srv, cfg := mockPlatformServer(t, mux)
		if !strings.Contains(cfg, srv.URL) {
			t.Fatalf("provider config %q does not contain server URL %q", cfg, srv.URL)
		}

		c, err := client.New(client.Config{Endpoint: srv.URL, Token: testBearerToken})
		if err != nil {
			t.Fatalf("client.New() error = %v", err)
		}

		var out map[string]string
		if err := c.DoJSON(context.Background(), http.MethodGet, "/ok", nil, &out, nil); err != nil {
			t.Fatalf("GET /ok error = %v", err)
		}
		if out["hello"] != "world" {
			t.Fatalf("GET /ok body = %v", out)
		}

		if err := c.DoJSON(context.Background(), http.MethodDelete, "/empty", nil, nil, nil); err != nil {
			t.Fatalf("DELETE /empty error = %v", err)
		}

		err = c.DoJSON(context.Background(), http.MethodGet, "/problem", nil, nil, nil)
		if !client.IsVersionConflict(err) {
			t.Fatalf("expected version conflict error, got %v", err)
		}
	})
}

func TestTestAccPreCheckPassesWhenConfigured(t *testing.T) {
	t.Setenv(EnvEndpoint, "https://my.optimi.com")
	t.Setenv(EnvToken, "test-token")
	testAccPreCheck(t)
}
