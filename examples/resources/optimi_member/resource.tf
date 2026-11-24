# Manage a tenant member with an authoritative set of customer roles.
resource "optimi_member" "alice" {
  tenant_id         = "11111111-1111-1111-1111-111111111111"
  member_id         = "22222222-2222-2222-2222-222222222222"
  display_name      = "Alice Example"
  active            = true
  roles             = ["customer-admin"]
  remove_on_destroy = false
}

# Manage member profile/active state without taking ownership of roles
# (allows optimi_member_role resources to assign roles independently).
resource "optimi_member" "bob" {
  tenant_id         = "11111111-1111-1111-1111-111111111111"
  member_id         = "33333333-3333-3333-3333-333333333333"
  display_name      = "Bob Example"
  active            = true
  remove_on_destroy = true
}
