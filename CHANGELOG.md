# Changelog

All notable changes to `terraform-provider-optimi` are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.3.0] - Unreleased

### Added

- `optimi_log_source` — manage a tenant log source and expose its ingest token as a sensitive attribute, with import.

## [0.2.0] - 2026-12-03

### Added

- `optimi_provider_account` — link a tenant provider account and manage `active`, with import.
- `optimi_provider_zone` — manage a provider zone or service scope of an account (`zone_name`, `active`), with import.

### Deprecated

- `optimi_host` and `optimi_hostname_provider` — hostnames are runtime inventory, not Terraform configuration. Use `optimi_provider_account` and `optimi_provider_zone`.

## [0.1.0] - 2026-12-02

Initial release of the Optimi Platform (MYO) OpenTofu / Terraform provider built on `terraform-plugin-framework` (Protocol v6).

### Added

- **Provider & OpenAPI Client:**
  - Typed Go HTTP client generated from the pinned Optimi Platform OpenAPI specification (`api/openapi.yaml` -> `internal/platformapi/` via `go tool oapi-codegen`).
  - Stdlib `net/http` client wrapper (`internal/client/`) enforcing HTTPS-only transport (with plain HTTP restricted to loopback hosts), redirect blocking (`http.ErrUseLastResponse`), strict `X-Optimi-Tenant` header scoping, RFC 7807 `application/problem+json` error decoding, and idempotency key support.
  - Provider configuration with environment variable fallbacks (`OPTIMI_ENDPOINT`, `OPTIMI_TOKEN`, `OPTIMI_TENANT_ID`, `OPTIMI_AUDIT_REASON`).
- **Managed Resources (12):**
  - `optimi_host` — Register and update tenant hostname inventory rows (`/v1/hosts`) with `active` lifecycle control.
  - `optimi_hostname_provider` — Upsert hostname-to-provider routing bindings (`/v1/hostname-providers`) with provider account, optional zone, and `active` control.
  - `optimi_tenant` — Provision and update customer or operator tenants with explicit `deactivate_on_destroy` lifecycle control.
  - `optimi_tenant_subscription` — Manage tenant edition subscriptions with `cancel_on_destroy` lifecycle control.
  - `optimi_tenant_entitlement` — Manage per-tenant feature entitlement overrides with semantic JSON limits comparison and reset-to-inherit on destroy.
  - `optimi_role` — Create, update (with `expectedVersion` optimistic concurrency and audit reasons), and delete custom `staff` or `customer` RBAC roles.
  - `optimi_member` — Manage existing tenant member profiles, active state, and optional authoritative role sets with `remove_on_destroy` control.
  - `optimi_member_role` — Manage individual customer role assignments for tenant members.
  - `optimi_member_feature` — Manage per-member feature access overrides (`allow`, `deny`, `inherit`).
  - `optimi_platform_user_access` — Manage directory-wide staff roles, staff tenant access, and account suspension with optimistic concurrency and audit reasons.
  - `optimi_invitation` — Create, edit (with `expectedGeneration` optimistic concurrency), and revoke tenant-scoped invitations.
  - `optimi_platform_invitation` — Create, edit, and revoke installation-wide customer and staff invitations.
  - Every managed resource supports `tofu import` / `terraform import`.
- **Data Sources (8):**
  - `optimi_current_user` — Inspect the authenticated identity and optional per-tenant effective scopes and offered features.
  - `optimi_features` — Read the installation-wide feature catalog.
  - `optimi_members` — List tenant members with pagination and optional staff-access inclusion.
  - `optimi_platform_user` — Look up platform directory users by UUID or exact email.
  - `optimi_roles` — Read built-in and custom RBAC roles with `kind` and `include_builtin` filters.
  - `optimi_scopes` — Read the registered application scope catalog.
  - `optimi_tenant` — Look up a single tenant by UUID or kebab-case slug.
  - `optimi_tenants` — List accessible tenants filtered by active status.
- **Testing, Documentation & Release Automation:**
  - Comprehensive offline unit test suite backed by `net/http/httptest` and `terraform-plugin-testing`.
  - Live end-to-end QA acceptance test suite (`internal/provider/acc_test.go`, gated behind `TF_ACC=1`) covering catalog data sources, custom roles, tenants, entitlements, invitations, and import verification.
  - Automated OpenTofu / Terraform Registry documentation generated and validated via `go tool tfplugindocs` (`make docs`) with CI freshness enforcement.
  - GoReleaser cross-platform build and registry manifest packaging configuration (`.goreleaser.yml`).
