# Look up a platform user by UUID.
data "optimi_platform_user" "by_id" {
  user_id = "11111111-1111-1111-1111-111111111111"
}

# Look up a platform user by email address (case-insensitive exact match).
data "optimi_platform_user" "by_email" {
  email = "alice@optimi.com"
}

output "alice_staff_roles" {
  value = data.optimi_platform_user.by_email.staff_roles
}

output "alice_staff_tenant_ids" {
  value = data.optimi_platform_user.by_email.staff_tenant_ids
}
