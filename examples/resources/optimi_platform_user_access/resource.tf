data "optimi_platform_user" "support_engineer" {
  email = "support@optimi.com"
}

# Grant a staff role and scoped Staff access to selected customer tenants.
resource "optimi_platform_user_access" "support_engineer" {
  user_id     = data.optimi_platform_user.support_engineer.id
  active      = true
  staff_roles = ["support-agent"]
  staff_tenant_ids = [
    "22222222-2222-2222-2222-222222222222",
    "33333333-3333-3333-3333-333333333333",
  ]
  audit_reason      = "Assign support-agent staff access via OpenTofu"
  revoke_on_destroy = true
}

# Manage a platform administrator without revoking access when removed from OpenTofu state.
resource "optimi_platform_user_access" "platform_admin" {
  user_id           = "11111111-1111-1111-1111-111111111111"
  active            = true
  staff_roles       = ["platform-admin"]
  audit_reason      = "Maintain platform-admin access via OpenTofu"
  revoke_on_destroy = false
}
