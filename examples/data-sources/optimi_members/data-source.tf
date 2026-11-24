# List customer members in the provider's default tenant.
data "optimi_members" "default" {}

# List all members in a specific tenant, including staff-access memberships (requires staff role).
data "optimi_members" "with_staff" {
  tenant_id     = "11111111-1111-1111-1111-111111111111"
  include_staff = true
}

output "member_emails" {
  value = [for m in data.optimi_members.default.members : m.email]
}
