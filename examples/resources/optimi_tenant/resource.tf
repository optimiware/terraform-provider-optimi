# Manage a customer tenant with an initial subscription plan and custom archive retention.
resource "optimi_tenant" "acme" {
  slug                   = "acme-corp"
  display_name           = "Acme Corporation"
  kind                   = "customer"
  plan                   = "business"
  active                 = true
  archive_retention_days = 14
  deactivate_on_destroy  = true
}

# Manage a tenant that remains untouched on Optimi Platform if removed from OpenTofu state.
resource "optimi_tenant" "partner" {
  slug                  = "partner-org"
  display_name          = "Partner Organization"
  deactivate_on_destroy = false
}
