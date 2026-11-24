# List all active tenants accessible to the authenticated caller (default).
data "optimi_tenants" "active" {}

# List all tenants, including inactive ones (requires staff permissions).
data "optimi_tenants" "all" {
  status = "all"
}

output "active_tenant_slugs" {
  value = [for t in data.optimi_tenants.active.tenants : t.slug]
}
