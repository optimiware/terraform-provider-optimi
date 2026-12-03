# A zone belongs to a provider account. Hostnames are runtime inventory; this
# resource only manages the routing scope.
resource "optimi_provider_zone" "example_com" {
  provider_account_id = optimi_provider_account.cloudflare.id
  external_zone_id    = "6e8adb504d28da49d0154e16ef55b498"
  zone_name           = "example.com"
}
