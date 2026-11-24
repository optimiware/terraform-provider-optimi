package provider

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/optimiware/terraform-provider-optimi/internal/client"
	"github.com/optimiware/terraform-provider-optimi/internal/platformapi"
)

// extractProviderData safely extracts *ProviderData from req.ProviderData in
// resource and data source Configure methods. A nil providerData returns nil
// without diagnostics (matching the framework lifecycle before provider
// configuration); an unexpected non-nil type appends an error diagnostic.
func extractProviderData(providerData any, diags *diag.Diagnostics) *ProviderData {
	if providerData == nil {
		return nil
	}

	data, ok := providerData.(*ProviderData)
	if !ok || data == nil {
		if diags != nil {
			got := fmt.Sprintf("%T", providerData)
			if ok && data == nil {
				got = "nil *provider.ProviderData"
			}
			diags.AddError(
				"Unexpected Provider Configure Data",
				fmt.Sprintf("Expected *provider.ProviderData, got: %s. Please report this issue to the provider developers.", got),
			)
		}
		return nil
	}

	return data
}

// resolveTenantID resolves the required tenant UUID for tenant-scoped Platform
// endpoints (sent in X-Optimi-Tenant). It prefers the trimmed attribute value
// and falls back to the provider's DefaultTenantID. When both are empty, an
// error diagnostic is appended (scoped to attrPath when non-empty).
//
// Intended for CRUD/Read operations; unknown attribute values are treated as
// unset so Optional+Computed attributes fall back to the provider default.
func resolveTenantID(attr types.String, data *ProviderData, attrPath path.Path, diags *diag.Diagnostics) string {
	if v := resolveOptionalTenantID(attr, data); v != "" {
		return v
	}

	const summary = "Missing Tenant ID"
	detail := fmt.Sprintf(
		"A tenant_id is required for this tenant-scoped operation. Set tenant_id on the resource/data source, in the provider configuration, or via the %s environment variable.",
		EnvTenantID,
	)
	if diags != nil {
		if len(attrPath.Steps()) > 0 {
			diags.AddAttributeError(attrPath, summary, detail)
		} else {
			diags.AddError(summary, detail)
		}
	}
	return ""
}

// resolveOptionalTenantID resolves an optional tenant UUID, preferring the
// trimmed attribute value and falling back to data.DefaultTenantID when data
// is non-nil. Returns "" without diagnostics when neither is set.
func resolveOptionalTenantID(attr types.String, data *ProviderData) string {
	if !attr.IsNull() && !attr.IsUnknown() {
		if v := strings.TrimSpace(attr.ValueString()); v != "" {
			return v
		}
	}
	if data != nil {
		if v := strings.TrimSpace(data.DefaultTenantID); v != "" {
			return v
		}
	}
	return ""
}

// resolveAuditReason resolves the audit reason for audited Platform mutations.
// It prefers the trimmed resource attribute, falls back to data.AuditReason,
// and finally to DefaultAuditReason. It validates that the resolved reason is
// between minAuditReasonRunes (3) and maxAuditReasonRunes (500) Unicode runes.
func resolveAuditReason(attr types.String, data *ProviderData, attrPath path.Path, diags *diag.Diagnostics) string {
	var reason string
	if !attr.IsNull() && !attr.IsUnknown() {
		reason = strings.TrimSpace(attr.ValueString())
	}
	if reason == "" && data != nil {
		reason = strings.TrimSpace(data.AuditReason)
	}
	if reason == "" {
		reason = DefaultAuditReason
	}

	if n := utf8.RuneCountInString(reason); n < minAuditReasonRunes || n > maxAuditReasonRunes {
		const summary = "Invalid Audit Reason"
		detail := fmt.Sprintf(
			"audit_reason must be between %d and %d characters (got %d).",
			minAuditReasonRunes,
			maxAuditReasonRunes,
			n,
		)
		if diags != nil {
			if len(attrPath.Steps()) > 0 {
				diags.AddAttributeError(attrPath, summary, detail)
			} else {
				diags.AddError(summary, detail)
			}
		}
		return ""
	}

	return reason
}

// addAPIErrorDiagnostic appends a structured error diagnostic for err.
// When err wraps or is a *client.APIError, it surfaces the HTTP status,
// Platform problem code (when present), and detail verbatim alongside guidance
// for common conflict states. Nil errors are ignored.
func addAPIErrorDiagnostic(diags *diag.Diagnostics, summary string, err error) {
	if err == nil || diags == nil {
		return
	}

	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr == nil {
		diags.AddError(summary, err.Error())
		return
	}

	msg := strings.TrimSpace(apiErr.Detail)
	if msg == "" {
		msg = strings.TrimSpace(apiErr.Title)
	}
	if msg == "" {
		msg = strings.TrimSpace(apiErr.RawBody)
	}
	if msg == "" {
		msg = http.StatusText(apiErr.StatusCode)
	}

	var detail string
	if apiErr.Code != "" {
		detail = fmt.Sprintf("Optimi Platform API returned HTTP %d (%s): %s", apiErr.StatusCode, apiErr.Code, msg)
	} else {
		detail = fmt.Sprintf("Optimi Platform API returned HTTP %d: %s", apiErr.StatusCode, msg)
	}

	appendSentence := func(base, extra string) string {
		trimmed := strings.TrimRight(base, " \t\n\r")
		if trimmed != "" && !strings.HasSuffix(trimmed, ".") && !strings.HasSuffix(trimmed, "!") && !strings.HasSuffix(trimmed, "?") {
			trimmed += "."
		}
		return trimmed + " " + extra
	}

	switch {
	case client.IsVersionConflict(apiErr):
		detail = appendSentence(detail, "Refresh state and retry the operation to resolve the concurrent modification.")
	case client.HasCode(apiErr, "role_builtin"):
		detail = appendSentence(detail, "Built-in roles are read-only and cannot be modified or deleted.")
	}

	diags.AddError(summary, detail)
}

// stringSetToSortedSlice extracts a types.Set of strings into a deterministically
// sorted slice. Returns nil for null or unknown sets, and a non-nil empty slice
// for a known empty set.
func stringSetToSortedSlice(ctx context.Context, set types.Set, diags *diag.Diagnostics) []string {
	if set.IsNull() || set.IsUnknown() {
		return nil
	}

	values := make([]string, 0, len(set.Elements()))
	d := set.ElementsAs(ctx, &values, false)
	if diags != nil {
		diags.Append(d...)
	}
	if d.HasError() {
		return nil
	}

	slices.Sort(values)
	return values
}

// sortedSliceToStringSet converts values into a non-null types.Set of strings
// sorted and deduplicated deterministically without mutating the input slice.
// Empty or nil slices produce an empty (non-null) set of types.StringType.
func sortedSliceToStringSet(ctx context.Context, values []string, diags *diag.Diagnostics) types.Set {
	if len(values) == 0 {
		set, d := types.SetValueFrom(ctx, types.StringType, []string{})
		if diags != nil {
			diags.Append(d...)
		}
		return set
	}

	copied := slices.Clone(values)
	slices.Sort(copied)
	copied = slices.Compact(copied)

	set, d := types.SetValueFrom(ctx, types.StringType, copied)
	if diags != nil {
		diags.Append(d...)
	}
	return set
}

// parseCompositeID splits a '/'-delimited import ID into expectedParts trimmed,
// non-empty segments.
func parseCompositeID(raw string, expectedParts int) ([]string, error) {
	if expectedParts <= 0 {
		return nil, fmt.Errorf("expectedParts must be positive, got %d", expectedParts)
	}
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("invalid import ID %q: expected %d '/'-separated parts", raw, expectedParts)
	}

	parts := strings.Split(raw, "/")
	if len(parts) != expectedParts {
		return nil, fmt.Errorf("invalid import ID %q: expected %d '/'-separated parts, got %d", raw, expectedParts, len(parts))
	}

	cleaned := make([]string, expectedParts)
	for i, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			return nil, fmt.Errorf("invalid import ID %q: segment %d must not be empty", raw, i+1)
		}
		cleaned[i] = trimmed
	}

	return cleaned, nil
}

// formatCompositeID joins parts with '/' for composite Terraform resource IDs.
func formatCompositeID(parts ...string) string {
	return strings.Join(parts, "/")
}

// tenantHeader wraps a non-empty tenantID for generated platformapi request
// parameter structs. Returns nil when tenantID is empty or whitespace-only.
func tenantHeader(tenantID string) *platformapi.TenantSelection {
	trimmed := strings.TrimSpace(tenantID)
	if trimmed == "" {
		return nil
	}
	v := platformapi.TenantSelection(trimmed)
	return &v
}

// newIdempotencyKey returns a random RFC 4122 version 4 UUID string suitable
// for the Platform API Idempotency-Key header.
func newIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand.Read failed: %v", err))
	}
	b[6] = (b[6] & 0x0f) | 0x40 // RFC 4122 version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
