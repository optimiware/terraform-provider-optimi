# Assign a single customer role to a tenant member independently of optimi_member.
resource "optimi_member_role" "bob_viewer" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  member_id = "33333333-3333-3333-3333-333333333333"
  role      = "customer-viewer"
}
