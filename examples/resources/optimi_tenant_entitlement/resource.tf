# Override the exports entitlement limits for a specific tenant.
resource "optimi_tenant_entitlement" "acme_exports" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  name      = "exports"
  enabled   = true
  limits_json = jsonencode({
    exports_per_month = 500
    rows_per_export   = 5000000
    retention_days    = 14
  })
}

# Enable the smartedge entitlement using the provider's default tenant_id.
resource "optimi_tenant_entitlement" "smartedge" {
  name    = "smartedge"
  enabled = true
}
