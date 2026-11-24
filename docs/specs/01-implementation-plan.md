# Implementation Plan: OpenAPI Client Codegen & Provider Delivery

Status: **Active Plan** (2026-11-24).

This plan defines how `terraform-provider-optimi` leverages `components/platform/packages/dashboard/openapi.yaml` via `oapi-codegen/v2` to generate strongly typed Go client code, and breaks provider delivery into parallelizable GitHub issues with explicit dependencies and disjoint file ownership.

## 1. OpenAPI Codegen Strategy

`components/platform` already maintains `packages/dashboard/openapi.yaml` (OpenAPI 3.1) as the single source of truth for the `/v1` API contract and uses `github.com/oapi-codegen/oapi-codegen/v2` (`go tool oapi-codegen`) to generate its server bindings. `terraform-provider-optimi` adopts the same toolchain for client generation.

### 1.1 Vendored Spec Snapshot (Standalone CI + One-Command Sync)

Because `terraform-provider-optimi` is an independent Git repository (attached to `workbench` as a submodule at `components/terraform-provider-optimi`), CI and external contributors must be able to build, test, and regenerate code without requiring `components/platform` to be checked out alongside it.

- **Pinned snapshot:** `api/openapi.yaml` stores the exact copy of `components/platform/packages/dashboard/openapi.yaml` that the generated client targets.
- **Provenance:** `api/OPENAPI_SOURCE` records the upstream `optimiware/platform` commit SHA and sync date.
- **Sync script:** `scripts/sync-openapi.sh [path-to-platform-repo]` copies `packages/dashboard/openapi.yaml` into `api/openapi.yaml`, records the source Git commit in `api/OPENAPI_SOURCE`, and runs `make generate`. Defaults to `../platform` when run inside `workbench`.

### 1.2 Scoped `oapi-codegen` Configuration

Rather than generating code for unrelated analytics/dashboard/spider/certificate endpoints, `internal/platformapi/oapi-codegen.yaml` scopes generation to the Tenant, RBAC, Identity, Entitlement, Subscription, Directory, and Invitation operations using `output-options.include-operation-ids`:

| Domain | Operation IDs |
| --- | --- |
| Identity & Feature Catalog | `getCurrentUser`, `getCurrentAccess`, `listFeatures` |
| Tenants | `getTenants`, `createTenant`, `getTenant`, `patchTenant` |
| Subscriptions & Entitlements | `listSubscriptions`, `createSubscription`, `patchSubscription`, `listEntitlements`, `patchEntitlement` |
| RBAC Roles & Scopes | `listScopes`, `listRoles`, `createRole`, `replaceRole`, `deleteRole` |
| Tenant Members & Features | `listMembers`, `getMember`, `patchMember`, `deleteMember`, `putMemberRole`, `deleteMemberRole`, `getMemberFeatures`, `putMemberFeature` |
| Platform Directory (Staff) | `listPlatformUsers`, `getPlatformUser`, `patchPlatformUser` |
| Invitations (Tenant & Platform) | `listInvitations`, `createInvitation`, `editInvitation`, `resendInvitation`, `revokeInvitation`, `listPlatformInvitations`, `createPlatformInvitation`, `editPlatformInvitation`, `resendPlatformInvitation`, `revokePlatformInvitation` |

Configuration conventions (matching `components/platform/platform/api/oapi-codegen.yaml`):

```yaml
package: platformapi
output: client.gen.go
generate:
  models: true
  client: true
compatibility:
  always-prefix-enum-values: true
output-options:
  include-operation-ids:
    - getCurrentUser
    # ... (full list above)
  type-mapping:
    string:
      formats:
        uuid:
          type: string
```

`go.mod` pins `oapi-codegen` with a Go `tool` directive (`tool github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen`), invoked via `//go:generate go tool oapi-codegen -config oapi-codegen.yaml ../../api/openapi.yaml` in `internal/platformapi/doc.go`.

### 1.3 Client Wrapper Boundary (`internal/client` -> `internal/platformapi`)

Generated `platformapi.ClientWithResponses` provides type-safe methods and compile-time enforcement of `X-Optimi-Tenant` (because `openapi.yaml` only declares the `X-Optimi-Tenant` parameter on tenant-scoped endpoints, installation-wide calls cannot accidentally send it).

`internal/client.Client` wraps `platformapi.ClientWithResponses` to preserve all security and ergonomics invariants in one place:

- Validates `Endpoint` (`https://` required; `http://` only on loopback) and builds `<origin>/v1` base URL.
- Configures `http.Client` with `DefaultTimeout` and `CheckRedirect` returning `http.ErrUseLastResponse` (no token leakage across redirects).
- Installs a `RequestEditorFn` that attaches `Authorization: Bearer <token>`, `Accept: application/json`, and `User-Agent: terraform-provider-optimi/<version>`.
- Exposes `API() *platformapi.ClientWithResponses` plus `CheckStatus(statusCode int, contentType string, body []byte) error` to normalize both RFC 7807 `application/problem+json` and middleware plain-text responses into `*client.APIError`.
- Keeps CI drift detection: `go generate ./... && git diff --exit-code internal/platformapi/`.

## 2. Parallel Delivery Waves & Dependency DAG

```mermaid
flowchart TD
    I1["#1 OpenAPI Snapshot & oapi-codegen Client"]
    I2["#2 Provider Helpers & Mock Test Harness"]
    I3["#3 RBAC Roles & Scopes"]
    I4["#4 Tenant Lifecycle"]
    I5["#5 Identity & Feature Data Sources"]
    I6["#6 Tenant Subscriptions & Entitlements"]
    I7["#7 Tenant Members, Roles & Features"]
    I8["#8 Platform Directory & Staff Access"]
    I9["#9 Tenant & Platform Invitations"]
    I10["#10 Registry Docs, QA Acceptance Suite & v0.1.0"]

    I1 --> I2
    I2 --> I3
    I2 --> I4
    I2 --> I5
    I4 --> I6
    I3 --> I7
    I4 --> I7
    I3 --> I8
    I4 --> I8
    I3 --> I9
    I4 --> I9
    I5 --> I10
    I6 --> I10
    I7 --> I10
    I8 --> I10
    I9 --> I10
```

### Wave 1 — Codegen & Shared Test Harness (Sequential)

1. **Issue #1 — OpenAPI snapshot, `oapi-codegen` client generation, and `internal/client` wrapper**
   - Blocks: `#2`
   - Owns: `api/`, `scripts/sync-openapi.sh`, `internal/platformapi/`, `internal/client/`, `go.mod`, `go.sum`, `Makefile`, `.github/workflows/ci.yml`.
2. **Issue #2 — Shared provider helpers, diagnostics, and offline Plugin Testing harness**
   - Depends on: `#1`
   - Blocks: `#3`, `#4`, `#5`
   - Owns: `internal/provider/helpers.go`, `internal/provider/helpers_test.go`, `internal/provider/testutil_test.go`, `internal/provider/provider.go`.

### Wave 2 — Core Catalog & Primary Resources (3 Parallel Tracks)

3. **Issue #3 — RBAC Role Catalog (`optimi_scopes`, `optimi_roles`, `optimi_role`)**
   - Depends on: `#2`
   - Owns: `internal/provider/*_scopes*`, `internal/provider/*_role*`, `examples/*/optimi_role*`, `examples/*/optimi_scopes*`.
4. **Issue #4 — Tenant Lifecycle (`optimi_tenants`, `optimi_tenant` data source & resource)**
   - Depends on: `#2`
   - Owns: `internal/provider/*_tenant.*`, `internal/provider/*_tenants*`, `examples/*/optimi_tenant*`.
5. **Issue #5 — Identity & Feature Catalog (`optimi_current_user`, `optimi_features`)**
   - Depends on: `#2`
   - Owns: `internal/provider/*_current_user*`, `internal/provider/*_features*`, `examples/*/optimi_current_user*`, `examples/*/optimi_features*`.

### Wave 3 — Plan Controls, Memberships, Staff Directory & Invitations (4 Parallel Tracks)

6. **Issue #6 — Tenant Subscriptions & Entitlements (`optimi_tenant_subscription`, `optimi_tenant_entitlement`)**
   - Depends on: `#4`
   - Owns: `internal/provider/*_subscription*`, `internal/provider/*_entitlement*`, `examples/resources/optimi_tenant_subscription/`, `examples/resources/optimi_tenant_entitlement/`.
7. **Issue #7 — Tenant Members, Roles & Feature Overrides (`optimi_members`, `optimi_member`, `optimi_member_role`, `optimi_member_feature`)**
   - Depends on: `#3`, `#4`
   - Owns: `internal/provider/*_member*`, `examples/*/optimi_member*`.
8. **Issue #8 — Platform Directory & Staff Access (`optimi_platform_user`, `optimi_platform_user_access`)**
   - Depends on: `#3`, `#4`
   - Owns: `internal/provider/*_platform_user*`, `examples/*/optimi_platform_user*`.
9. **Issue #9 — Tenant & Platform Invitations (`optimi_invitation`, `optimi_platform_invitation`)**
   - Depends on: `#3`, `#4`
   - Owns: `internal/provider/*_invitation*`, `examples/resources/optimi_invitation/`, `examples/resources/optimi_platform_invitation/`.

### Wave 4 — Documentation, Live QA Acceptance & Release Readiness

10. **Issue #10 — Automated provider docs (`tfplugindocs`), Platform QA acceptance tests, and `v0.1.0` readiness**
    - Depends on: `#5`, `#6`, `#7`, `#8`, `#9`
    - Owns: `docs/` (generated provider docs), `templates/` (if needed), acceptance tests (`*_acc_test.go`), `CHANGELOG.md`, `README.md`, `AGENTS.md`, `.github/workflows/ci.yml`.

## 3. Shared Registration & Merge Hygiene

Only `internal/provider/provider.go` (`Resources()` and `DataSources()` slices) is touched by multiple parallel PRs. Keep both slices sorted alphabetically by resource/data-source name so rebases across parallel PRs resolve trivially and deterministically.
