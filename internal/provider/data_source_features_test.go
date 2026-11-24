package provider

import (
	"net/http"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
)

func TestFeaturesDataSource_List(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	var returnEmpty atomic.Bool

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/features", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer "+testBearerToken {
			writeProblem(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		if vals := r.Header.Values(client.TenantHeader); len(vals) > 0 {
			writeProblem(w, http.StatusForbidden, "tenant_header_forbidden", "X-Optimi-Tenant must be omitted on GET /v1/features")
			return
		}
		if returnEmpty.Load() {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		writeJSON(w, http.StatusOK, []map[string]any{
			{
				"key":         "spider",
				"label":       "SEO Spider",
				"description": "Crawl sites and report indexability issues.",
				"entitlement": "spider",
			},
			{
				"key":         "purge",
				"label":       "Cache Purge",
				"description": "Purge CDN cache entries by URL or tag.",
			},
		})
	})

	// Configure a provider-level default tenant_id to verify GET /v1/features
	// still omits X-Optimi-Tenant.
	_, providerCfg := mockPlatformServerWithTenant(t, mux, "11111111-1111-1111-1111-111111111111")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_features" "all" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.#", "2"),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.0.key", "spider"),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.0.label", "SEO Spider"),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.0.description", "Crawl sites and report indexability issues."),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.0.entitlement", "spider"),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.1.key", "purge"),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.1.label", "Cache Purge"),
					resource.TestCheckResourceAttr("data.optimi_features.all", "features.1.description", "Purge CDN cache entries by URL or tag."),
					resource.TestCheckNoResourceAttr("data.optimi_features.all", "features.1.entitlement"),
				),
			},
			{
				PreConfig: func() {
					returnEmpty.Store(true)
				},
				Config: providerCfg + `
data "optimi_features" "empty" {}
`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.optimi_features.empty", "features.#", "0"),
				),
			},
		},
	})

	if calls.Load() == 0 {
		t.Fatal("expected GET /v1/features to be called")
	}
}

func TestFeaturesDataSource_Error(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/features", func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
	})

	_, providerCfg := mockPlatformServer(t, mux)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProtoV6ProviderFactories(),
		Steps: []resource.TestStep{
			{
				Config: providerCfg + `
data "optimi_features" "all" {}
`,
				ExpectError: regexp.MustCompile(`HTTP 401 \(unauthorized\): invalid\s+bearer\s+token`),
			},
		},
	})
}
