# A log source binds a provider zone to the ingest pipeline and exposes its
# sensitive token. The token stays in OpenTofu state; never commit it.
resource "optimi_log_source" "main" {
  provider_account_id = optimi_provider_account.cloudflare.id
  provider_zone_id    = optimi_provider_zone.example_com.id
  name                = "cloudflare-http-example.com"
}
