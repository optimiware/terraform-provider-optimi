# terraform-provider-optimi

OpenTofu / Terraform provider for configuring **Optimi Platform (MYO)** tenants and role-based access control (RBAC) as code.

## Status

**Foundation ready (pre-`v0.1.0`).**

- **Implemented:** Go module, `terraform-plugin-framework` (Protocol v6) provider skeleton, stdlib HTTP client (`internal/client`) with HTTPS/loopback enforcement, redirect protection, explicit `X-Optimi-Tenant` scoping, and RFC 7807 `application/problem+json` error handling, unit tests, OpenTofu examples, Makefile, and GitHub Actions CI/release workflows.
- **Planned (not yet implemented):** `oapi-codegen` typed client generated from `components/platform/packages/dashboard/openapi.yaml`, plus managed resources and data sources for tenants, custom RBAC roles, scopes, tenant members, role assignments, member feature overrides, staff access, invitations, and tenant entitlements. See [`docs/specs/00-architecture.md`](docs/specs/00-architecture.md) and [`docs/specs/01-implementation-plan.md`](docs/specs/01-implementation-plan.md).

## Provider Configuration

```hcl
terraform {
  required_providers {
    optimi = {
      source  = "optimiware/optimi"
      version = "~> 0.1"
    }
  }
}

provider "optimi" {
  endpoint     = "https://my.optimi.com"
  token        = var.optimi_token
  tenant_id    = var.optimi_tenant_id # optional default for tenant-scoped resources
  audit_reason = "Managed by OpenTofu"
}
```

Every provider attribute also supports an environment variable fallback:

| Attribute | Environment Variable | Required | Description |
| --- | --- | --- | --- |
| `endpoint` | `OPTIMI_ENDPOINT` | Yes | Base origin of the Optimi Platform API (`https://...`, or `http://` on loopback only). |
| `token` | `OPTIMI_TOKEN` | Yes | Bearer access token for the Optimi Platform `/v1` API (sensitive). |
| `tenant_id` | `OPTIMI_TENANT_ID` | No | Default tenant UUID sent in `X-Optimi-Tenant` for tenant-scoped resources. Never sent on installation-wide endpoints. |
| `audit_reason` | `OPTIMI_AUDIT_REASON` | No | Default audit reason (3–500 characters) sent on audited Platform mutations (default: `Managed by OpenTofu (terraform-provider-optimi)`). |

## Planned Resource Surface

Designed directly against `components/platform` (`/v1` API):

### Tenants

- `optimi_tenant` (resource & data source) — Provision and manage customer/operator tenants (`POST /v1/tenants`, `GET /v1/tenants/{tenantId}`, `PATCH /v1/tenants/{tenantId}`).
- `optimi_tenants` (data source) — List accessible tenants (`GET /v1/tenants`).
- `optimi_tenant_subscription` (resource) — Manage tenant plan subscriptions (`GET/POST /v1/subscriptions`, `PATCH /v1/subscriptions/{subscriptionId}`).
- `optimi_tenant_entitlement` (resource) — Manage per-tenant feature entitlement overrides (`GET /v1/entitlements`, `PATCH /v1/entitlements/{name}`).

### RBAC

- `optimi_scopes` (data source) — Read the registered application scope catalog (`GET /v1/scopes`).
- `optimi_roles` (data source) — Read built-in and custom roles (`GET /v1/roles`).
- `optimi_role` (resource) — Create, update, and delete custom staff or customer roles (`POST /v1/roles`, `PUT /v1/roles/{name}`, `DELETE /v1/roles/{name}`).
- `optimi_member` / `optimi_member_role` (resources) — Manage tenant member status and role grants (`GET/PATCH/DELETE /v1/members/{memberId}`, `PUT/DELETE /v1/members/{memberId}/roles/{role}`).
- `optimi_member_feature` (resource) — Manage per-member feature overrides (`GET /v1/members/{memberId}/features`, `PUT /v1/members/{memberId}/features/{feature}`).
- `optimi_platform_user` (resource & data source) — Manage directory-wide staff roles, staff tenant access, and account status (`GET/PATCH /v1/platform/users/{userId}`).
- `optimi_invitation` / `optimi_platform_invitation` (resources) — Manage pending tenant and platform invitations.

## Repository Layout

```text
.
├── AGENTS.md                       # Engineering and agent guidelines
├── Makefile                        # Local check, build, test, and install targets
├── README.md
├── main.go                         # Provider plugin entrypoint (Protocol v6)
├── terraform-registry-manifest.json
├── docs/
│   └── specs/
│       ├── 00-architecture.md      # Platform API contract mapping & invariants
│       └── 01-implementation-plan.md # OpenAPI codegen strategy & parallel delivery waves
├── examples/
│   ├── dev.tfrc.example            # Local OpenTofu dev_overrides configuration
│   └── provider/
│       └── provider.tf             # Example provider configuration
└── internal/
    ├── client/                     # Stdlib HTTP client for Optimi Platform /v1 API
    └── provider/                   # terraform-plugin-framework provider implementation
```

## Local Development

### Prerequisites

- Go `1.27+`
- OpenTofu (`tofu`) for running examples and local smoke checks

### Verification & Build

```bash
make check    # gofmt, go vet, go test -race, go build, tofu fmt -check
make test     # unit tests with race detector
make build    # build dist/terraform-provider-optimi
```

### Testing Locally With OpenTofu

1. Build the local binary:
   ```bash
   make build
   ```
2. Copy [`examples/dev.tfrc.example`](examples/dev.tfrc.example) to a local `.tfrc` file (outside Git, e.g. `.local/dev.tfrc`) and point `dev_overrides` at `$(pwd)/dist`.
3. Run OpenTofu with `TF_CLI_CONFIG_FILE`:
   ```bash
   TF_CLI_CONFIG_FILE="$(pwd)/.local/dev.tfrc" tofu -chdir=examples/provider plan
   ```

## Contributing

Read [`AGENTS.md`](AGENTS.md) and [`docs/specs/00-architecture.md`](docs/specs/00-architecture.md) before opening a pull request.
