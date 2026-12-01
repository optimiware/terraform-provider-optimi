# terraform-provider-optimi

OpenTofu / Terraform provider for declaratively configuring **Optimi Platform (MYO)** tenants and role-based access control (RBAC) as code.

Built on HashiCorp's `terraform-plugin-framework` (Protocol v6) and compatible with both OpenTofu and Terraform.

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

Every provider attribute also supports an environment variable fallback (see [`docs/index.md`](docs/index.md)):

| Attribute | Environment Variable | Required | Description |
| --- | --- | --- | --- |
| `endpoint` | `OPTIMI_ENDPOINT` | Yes | Base origin of the Optimi Platform API (`https://...`, or `http://` on loopback only). |
| `token` | `OPTIMI_TOKEN` | Yes | Bearer access token for the Optimi Platform `/v1` API (sensitive). |
| `tenant_id` | `OPTIMI_TENANT_ID` | No | Default tenant UUID sent in `X-Optimi-Tenant` for tenant-scoped resources. Never sent on installation-wide endpoints. |
| `audit_reason` | `OPTIMI_AUDIT_REASON` | No | Default audit reason (3–500 characters) sent on audited Platform mutations (default: `Managed by OpenTofu (terraform-provider-optimi)`). |

## Supported Resources And Data Sources

Full schema, usage examples, and import commands are generated in [`docs/`](docs/index.md).

### Managed Resources

| Resource | Scope | Description |
| --- | --- | --- |
| [`optimi_host`](docs/resources/host.md) | Tenant-scoped | Register or update a hostname inventory row (`/v1/hosts`); the hostname is immutable. |
| [`optimi_hostname_provider`](docs/resources/hostname_provider.md) | Tenant-scoped | Route a registered hostname to a provider account and optional zone (`/v1/hostname-providers`). |
| [`optimi_tenant`](docs/resources/tenant.md) | Installation-wide | Provision and update customer or operator tenants (`deactivate_on_destroy` controls destroy behavior). |
| [`optimi_tenant_subscription`](docs/resources/tenant_subscription.md) | Tenant-scoped | Manage tenant edition subscriptions (`cancel_on_destroy` controls destroy behavior). |
| [`optimi_tenant_entitlement`](docs/resources/tenant_entitlement.md) | Tenant-scoped | Manage per-tenant feature entitlement overrides and JSON limits (resets to `inherit` on destroy). |
| [`optimi_role`](docs/resources/role.md) | Installation-wide | Create, update, and delete custom `staff` or `customer` RBAC roles. |
| [`optimi_member`](docs/resources/member.md) | Tenant-scoped | Manage existing tenant member profiles, active state, and optional authoritative role sets. |
| [`optimi_member_role`](docs/resources/member_role.md) | Tenant-scoped | Assign or remove a single customer role on a tenant member. |
| [`optimi_member_feature`](docs/resources/member_feature.md) | Tenant-scoped | Manage per-member feature access overrides (`allow`, `deny`, `inherit`). |
| [`optimi_platform_user_access`](docs/resources/platform_user_access.md) | Installation-wide | Manage directory-wide staff roles, staff tenant access, and account active status. |
| [`optimi_invitation`](docs/resources/invitation.md) | Tenant-scoped | Create, edit, and revoke tenant-scoped invitations. |
| [`optimi_platform_invitation`](docs/resources/platform_invitation.md) | Installation-wide | Create, edit, and revoke customer or staff invitations via the platform directory. |

### Data Sources

| Data Source | Scope | Description |
| --- | --- | --- |
| [`optimi_current_user`](docs/data-sources/current_user.md) | Mixed | Read the authenticated identity (`GET /v1/me`) and optional per-tenant effective scopes/features (`GET /v1/me/access`). |
| [`optimi_features`](docs/data-sources/features.md) | Installation-wide | List the installation feature catalog (`GET /v1/features`). |
| [`optimi_members`](docs/data-sources/members.md) | Tenant-scoped | List members in a tenant (`GET /v1/members`), optionally including staff-access memberships. |
| [`optimi_platform_user`](docs/data-sources/platform_user.md) | Installation-wide | Look up a platform directory user by `user_id` or exact `email`. |
| [`optimi_roles`](docs/data-sources/roles.md) | Installation-wide | List built-in and custom RBAC roles (`GET /v1/roles`), filtered by `kind` or `include_builtin`. |
| [`optimi_scopes`](docs/data-sources/scopes.md) | Installation-wide | List registered application scopes (`GET /v1/scopes`). |
| [`optimi_tenant`](docs/data-sources/tenant.md) | Installation-wide | Look up a single tenant by `id` or `slug`. |
| [`optimi_tenants`](docs/data-sources/tenants.md) | Installation-wide | List accessible tenants filtered by `status` (`active`, `inactive`, `all`). |

## Repository Layout

```text
.
├── AGENTS.md                       # Engineering and agent guidelines
├── CHANGELOG.md                    # Release changelog
├── Makefile                        # Codegen, docs, check, test, build, and install targets
├── README.md
├── main.go                         # Provider plugin entrypoint (Protocol v6)
├── terraform-registry-manifest.json
├── api/
│   ├── openapi.yaml                # Pinned Optimi Platform OpenAPI snapshot
│   └── oapi-codegen.yaml           # oapi-codegen configuration
├── docs/
│   ├── index.md                    # Generated provider reference
│   ├── resources/                  # Generated resource docs (10)
│   ├── data-sources/               # Generated data source docs (8)
│   └── specs/
│       ├── 00-architecture.md      # Platform API contract mapping & invariants
│       └── 01-implementation-plan.md
├── examples/
│   ├── dev.tfrc.example            # Local OpenTofu dev_overrides configuration
│   ├── provider/                   # Example provider configuration
│   ├── resources/                  # Example HCL & import.sh for every resource
│   └── data-sources/               # Example HCL for every data source
└── internal/
    ├── platformapi/                # Generated OpenAPI types & client (do not edit manually)
    ├── client/                     # Stdlib HTTP client wrapper (auth, security invariants, RFC 7807)
    └── provider/                   # terraform-plugin-framework resources, data sources, and tests
```

## Local Development

### Prerequisites

- Go `1.27+`
- OpenTofu (`tofu`) for running examples, local smoke checks, and provider tests
- Podman (`podman` + `podman compose`) if running acceptance tests against the local Optimi Platform QA stack

### Make Targets

```bash
make generate  # Regenerate internal/platformapi/ from api/openapi.yaml via go tool oapi-codegen
make docs      # Generate and validate registry docs under docs/ via go tool tfplugindocs
make check     # Run fmt-check, vet, unit tests (-race), build, and tofu fmt -check
make test      # Run offline unit tests with the race detector
make testacc   # Run live acceptance tests (requires TF_ACC=1, OPTIMI_ENDPOINT, OPTIMI_TOKEN)
make build     # Build dist/terraform-provider-optimi
make clean     # Remove build artifacts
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

### Running Acceptance Tests Against The Local Platform QA Stack

The acceptance test suite (`internal/provider/acc_test.go`) is gated behind `TF_ACC=1` and skips automatically during `make test`. It creates uniquely named synthetic resources (`tf-acc-<hex>`) and cleans them up on teardown.

1. From the `components/platform` repository, start the disposable local QA stack (uses Podman and OAuthSonas):
   ```bash
   cd ../platform
   scripts/qa/up.sh
   ```
   When ready, the dashboard API listens on `http://127.0.0.1:18080` and OAuthSonas listens on `http://127.0.0.1:8181`.
2. Obtain a short-lived synthetic bearer token for the `platform-admin` QA persona (for example by signing in via `http://127.0.0.1:18080` -> **Continue with single sign-on** -> `platform-admin`, via `optictl auth login --api-url http://127.0.0.1:18080`, or via OAuthSonas PKCE with `client_id=dashboard` and `audience=https://api.optimicdn.test`). Never commit tokens to Git.
3. Export the endpoint and bearer token in your shell and run `make testacc`:
   ```bash
   export OPTIMI_ENDPOINT="http://127.0.0.1:18080"
   export OPTIMI_TOKEN="<platform-admin-qa-access-token>"
   make testacc
   ```
   To also run `TestAccInvitationLifecycle`, first configure Platform's invitation prerequisites on the QA stack (`notifications/email` enabled with a registered provider and sender, `platform/urls` with a `dashboard` URL, and the encrypted `invitations/token-key` secret of at least 32 bytes), then run with `OPTIMI_ACC_INVITATIONS=1 make testacc` (note that the invitation edit step waits out Platform's 60-second `ResendCooldown`).
4. Tear down the local QA stack when finished:
   ```bash
   cd ../platform
   scripts/qa/down.sh
   ```

## Contributing

Read [`AGENTS.md`](AGENTS.md) and [`docs/specs/00-architecture.md`](docs/specs/00-architecture.md) before opening a pull request.
