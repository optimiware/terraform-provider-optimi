# Register a hostname in the tenant inventory. Bind it to a provider account
# with optimi_hostname_provider before routing or purging traffic.
resource "optimi_host" "www" {
  hostname = "www.example.com"
  active   = true
}
