# Read the authenticated identity without selecting a tenant.
data "optimi_current_user" "me" {}

# Read the authenticated identity along with effective scopes and offered
# features for a specific tenant.
data "optimi_current_user" "tenant_access" {
  tenant_id = "11111111-1111-1111-1111-111111111111"
}

output "current_user_subject" {
  value = data.optimi_current_user.me.subject
}

output "tenant_effective_scopes" {
  value = data.optimi_current_user.tenant_access.effective_scopes
}

output "tenant_offered_features" {
  value = data.optimi_current_user.tenant_access.offered_features
}
