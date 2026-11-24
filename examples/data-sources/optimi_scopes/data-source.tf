# List every registered scope in the Optimi Platform installation.
data "optimi_scopes" "all" {}

output "staff_only_scopes" {
  description = "Registered scopes restricted to staff roles."
  value       = [for s in data.optimi_scopes.all.scopes : s.name if s.audience == "staff"]
}
