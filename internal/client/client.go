// Package client implements a minimal standard-library HTTP client for the
// Optimi Platform /v1 API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

const (
	// TenantHeader narrows a request to a single authorized tenant.
	// Installation-wide routes (such as /v1/roles and /v1/platform/*) must omit it.
	TenantHeader = "X-Optimi-Tenant"

	// IdempotencyKeyHeader carries a caller-supplied idempotency key on supported POST routes.
	IdempotencyKeyHeader = "Idempotency-Key"

	// DefaultTimeout is applied when no custom HTTPClient is provided.
	DefaultTimeout = 30 * time.Second

	maxResponseBytes = 16 << 20 // 16 MiB
)

// Config configures an Optimi Platform API Client.
type Config struct {
	Endpoint   string
	Token      string
	UserAgent  string
	HTTPClient *http.Client
}

// RequestOptions configures per-request headers and query parameters.
type RequestOptions struct {
	// TenantID sets X-Optimi-Tenant when non-empty. Leave empty for
	// installation-wide routes.
	TenantID string
	// IdempotencyKey sets Idempotency-Key when non-empty.
	IdempotencyKey string
	// Query appends URL query parameters to the resolved request URL.
	Query url.Values
}

// Client talks to the Optimi Platform /v1 API.
type Client struct {
	baseURL    *url.URL
	token      string
	userAgent  string
	httpClient *http.Client
	api        *platformapi.ClientWithResponses
}

// ParseEndpoint validates a Platform API origin. HTTPS is required for all
// non-loopback hosts; plain HTTP is allowed only for localhost and loopback IPs.
func ParseEndpoint(raw string) (*url.URL, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return nil, errors.New("endpoint is required")
	}

	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid endpoint %q", raw)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("endpoint %q must be an origin (scheme and host only)", raw)
	}

	switch u.Scheme {
	case "https":
	case "http":
		host := u.Hostname()
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("endpoint %q must use https (plain http is allowed only for loopback hosts)", raw)
		}
	default:
		return nil, fmt.Errorf("endpoint %q must use https", raw)
	}

	return u, nil
}

// NewHTTPClient returns an http.Client configured with DefaultTimeout and
// redirect following disabled so bearer tokens are never forwarded across origins.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout: DefaultTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// New validates cfg and builds a Client.
func New(cfg Config) (*Client, error) {
	baseURL, err := ParseEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}

	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, errors.New("token is required")
	}

	userAgent := strings.TrimSpace(cfg.UserAgent)
	if userAgent == "" {
		userAgent = "terraform-provider-optimi/dev"
	}

	httpClient := NewHTTPClient()
	if cfg.HTTPClient != nil {
		cloned := *cfg.HTTPClient
		cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		httpClient = &cloned
	}

	apiClient, err := platformapi.NewClientWithResponses(
		baseURL.String()+"/v1",
		platformapi.WithHTTPClient(httpClient),
		platformapi.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Accept", "application/json")
			req.Header.Set("User-Agent", userAgent)
			return nil
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("create platform API client: %w", err)
	}

	return &Client{
		baseURL:    baseURL,
		token:      token,
		userAgent:  userAgent,
		httpClient: httpClient,
		api:        apiClient,
	}, nil
}

// API returns the generated OpenAPI client preconfigured with the validated
// /v1 server URL, bearer authentication, User-Agent, and redirect protection.
func (c *Client) API() *platformapi.ClientWithResponses {
	return c.api
}

// BaseURL returns a copy of the validated API origin.
func (c *Client) BaseURL() *url.URL {
	cp := *c.baseURL
	return &cp
}

// Resolve maps a relative API path (such as "/tenants" or "/v1/roles") onto the
// configured API origin under /v1. Absolute URLs and dot segments are rejected.
func (c *Client) Resolve(apiPath string, query url.Values) (*url.URL, error) {
	if !strings.HasPrefix(apiPath, "/") || strings.HasPrefix(apiPath, "//") || strings.Contains(apiPath, "://") {
		return nil, fmt.Errorf("API path %q must be a relative path starting with /", apiPath)
	}

	parsed, err := url.Parse(apiPath)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid API path %q", apiPath)
	}

	for _, seg := range strings.Split(parsed.Path, "/") {
		if seg == "." || seg == ".." {
			return nil, fmt.Errorf("API path %q must not contain dot segments", apiPath)
		}
	}

	if parsed.Path != "/v1" && !strings.HasPrefix(parsed.Path, "/v1/") {
		parsed.Path = "/v1" + parsed.Path
		if parsed.RawPath != "" {
			parsed.RawPath = "/v1" + parsed.RawPath
		}
	}

	out := *c.baseURL
	out.Path = parsed.Path
	out.RawPath = parsed.RawPath

	merged := parsed.Query()
	for k, vals := range query {
		for _, v := range vals {
			merged.Add(k, v)
		}
	}
	out.RawQuery = merged.Encode()

	return &out, nil
}

// DoJSON sends an authenticated JSON request to the Platform API and decodes a
// successful JSON response into respBody when respBody is non-nil.
func (c *Client) DoJSON(ctx context.Context, method, apiPath string, reqBody, respBody any, opts *RequestOptions) error {
	var query url.Values
	if opts != nil {
		query = opts.Query
	}

	targetURL, err := c.Resolve(apiPath, query)
	if err != nil {
		return err
	}

	var bodyReader io.Reader
	if reqBody != nil {
		payload, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encode request body for %s %s: %w", method, apiPath, err)
		}
		bodyReader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, targetURL.String(), bodyReader)
	if err != nil {
		return fmt.Errorf("build request %s %s: %w", method, apiPath, err)
	}

	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if opts != nil {
		if tenantID := strings.TrimSpace(opts.TenantID); tenantID != "" {
			req.Header.Set(TenantHeader, tenantID)
		}
		if key := strings.TrimSpace(opts.IdempotencyKey); key != "" {
			req.Header.Set(IdempotencyKeyHeader, key)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, targetURL.Path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read response %s %s: %w", method, targetURL.Path, err)
	}
	if len(data) > maxResponseBytes {
		return fmt.Errorf("response from %s %s exceeded %d bytes", method, targetURL.Path, maxResponseBytes)
	}

	if err := CheckStatus(resp.StatusCode, resp.Header.Get("Content-Type"), data); err != nil {
		return err
	}

	if respBody == nil || resp.StatusCode == http.StatusNoContent || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}

	if err := json.Unmarshal(data, respBody); err != nil {
		return fmt.Errorf("decode response %s %s: %w", method, targetURL.Path, err)
	}
	return nil
}
