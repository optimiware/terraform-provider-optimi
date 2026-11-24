# Explicitly allow a catalog feature for a tenant member.
resource "optimi_member_feature" "bob_purge" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  member_id = "33333333-3333-3333-3333-333333333333"
  feature   = "purge"
  access    = "allow"
}

# Explicitly deny a catalog feature for a tenant member.
resource "optimi_member_feature" "bob_spider" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
  member_id = "33333333-3333-3333-3333-333333333333"
  feature   = "spider"
  access    = "deny"
}
