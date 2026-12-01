# Route a registered hostname to a Cloudflare provider account and zone. The
# hostname row must already exist (see optimi_host).
resource "optimi_hostname_provider" "cloudflare" {
  hostname            = "www.example.com"
  provider_account_id = "33333333-3333-3333-3333-333333333333"
  provider_zone_id    = "44444444-4444-4444-4444-444444444444"
  active              = true
}
