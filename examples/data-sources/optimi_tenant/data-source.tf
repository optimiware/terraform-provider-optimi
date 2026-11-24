# Look up a tenant by its UUID.
data "optimi_tenant" "by_id" {
  id = "11111111-1111-1111-1111-111111111111"
}

# Look up a tenant by its kebab-case slug.
data "optimi_tenant" "by_slug" {
  slug = "acme-corp"
}

output "tenant_archive_retention_days" {
  value = data.optimi_tenant.by_slug.archive_retention_days
}
