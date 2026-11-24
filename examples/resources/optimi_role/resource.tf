# Manage a custom customer role in the Optimi Platform RBAC catalog.
resource "optimi_role" "analytics_viewer" {
  name        = "analytics-viewer"
  kind        = "customer"
  label       = "Analytics Viewer"
  description = "Read-only access to analytics dashboards and exports."
  scopes = [
    "analytics:logs:read",
    "analytics:export:read",
  ]
  audit_reason = "Provision analytics-viewer custom role via OpenTofu"
}
