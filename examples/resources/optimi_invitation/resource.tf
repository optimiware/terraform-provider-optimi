# Invite a user to a specific tenant with customer roles.
resource "optimi_invitation" "analyst" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  email     = "analyst@example.com"
  roles = [
    "customer-viewer",
  ]
}

# Invite a user using the provider's default tenant_id.
resource "optimi_invitation" "admin" {
  email = "admin@example.com"
  roles = [
    "customer-admin",
  ]
}
