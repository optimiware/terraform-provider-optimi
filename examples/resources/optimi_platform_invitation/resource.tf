# Invite a platform employee targeting an operator organization with optional Staff access to customer tenants.
resource "optimi_platform_invitation" "sre" {
  tenant_id = "00000000-0000-0000-0000-000000000001"
  email     = "sre@optimi.example"
  roles = [
    "platform-admin",
  ]
  staff_tenant_ids = [
    "11111111-1111-1111-1111-111111111111",
    "22222222-2222-2222-2222-222222222222",
  ]
}

# Invite a customer user via the installation-wide platform directory endpoint.
resource "optimi_platform_invitation" "customer_admin" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  email     = "owner@customer.example"
  roles = [
    "customer-admin",
  ]
}
