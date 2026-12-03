# Link an existing provider account to the tenant. The provider ID comes from
# the Optimi provider registry (cloudflare, fastly or cdnetworks).
resource "optimi_provider_account" "cloudflare" {
  provider_id         = "533cb80a-2b9c-4eb1-b4dc-1e7868fddd1f"
  external_account_id = "da0f618e2d0a3add4d731576fa5e0107"
}
