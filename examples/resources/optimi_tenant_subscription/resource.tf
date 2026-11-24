# Provision a Business edition subscription for a specific tenant.
resource "optimi_tenant_subscription" "acme" {
  tenant_id         = "11111111-1111-1111-1111-111111111111"
  plan              = "business"
  status            = "active"
  cancel_on_destroy = true
}

# Manage a subscription using the provider's default tenant_id without cancelling on destroy.
resource "optimi_tenant_subscription" "default_tenant" {
  plan              = "essential"
  cancel_on_destroy = false
}
