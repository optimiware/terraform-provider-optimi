# List all roles (built-in and custom) in the Optimi Platform catalog.
data "optimi_roles" "all" {}

# List only custom customer roles.
data "optimi_roles" "custom_customer" {
  kind            = "customer"
  include_builtin = false
}

output "custom_customer_role_names" {
  description = "Names of custom customer roles in the installation."
  value       = [for r in data.optimi_roles.custom_customer.roles : r.name]
}
