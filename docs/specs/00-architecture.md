# Architecture And Implementation Blueprint

Status: **Foundation** (2026-11-24). This document maps the Optimi Platform (`components/platform`) `/v1` API contracts for **tenants** and **RBAC** onto `terraform-provider-optimi` resources, data sources, and client primitives.

Authoritative upstream contracts in `components/platform`:

- HTTP schemas: `packages/dashboard/openapi.yaml`
- Routes and authorization policies: `platform/api/mux.go`
- Identity and authorization specs: `docs/specs/04-identity.md`, `docs/specs/05-authorization.md`, `docs/specs/21-invitations.md`

## 1. Design Principles

1. **Protocol v6 (`terraform-plugin-framework`):** Native compatibility with OpenTofu and Terraform, typed schemas, plan modifiers, and structured diagnostics.
2. **Thin stdlib client (`internal/client`):** Zero third-party HTTP dependencies; strict separation between wire types/HTTP mechanics and Terraform schema state models.
3. **Explicit tenancy boundaries:** Every API method declares whether it is **installation-wide** (never sends `X-Optimi-Tenant`) or **tenant-scoped** (always sends `X-Optimi-Tenant: <tenantId>`).
4. **Fail-closed security:** HTTPS required for non-loopback origins, HTTP redirects disabled so bearer tokens cannot leak, sensitive attributes marked `Sensitive: true`, and no credential logging.
5. **Respect Platform invariants:** Built-in roles are read-only, optimistic concurrency versions/generations are tracked and checked, audit reasons (3–500 chars) are always provided on audited mutations, and last-admin protections are surfaced verbatim as diagnostics.

## 2. Authentication And Transport

- **Current auth model:** `Authorization: Bearer <token>` where `<token>` is a verified OIDC access token (for example obtained via `optictl` or an Auth0 M2M grant when enabled on Platform).
- **Base URL:** Origin only (`https://my.optimi.com`, or `http://127.0.0.1:18080` / `http://localhost:18080` for local QA). All API paths resolve under `/v1/...`.
- **Error contract:** Platform handlers emit RFC 7807 `application/problem+json` (`type`, `title`, `status`, `code`, `detail`), while middleware (`authenticate`, `requireScope`, `tenantAccess`, `noTenantSelection`) may emit plain text via `http.Error`. `internal/client.APIError` parses both into structured errors.

## 3. Platform API Surface Map

### 3.1 Tenants (Installation-Wide + Tenant-Scoped)

| Capability | Platform Endpoint | Scope / Reach | `X-Optimi-Tenant` | Notes |
| --- | --- | --- | --- | --- |
| List tenants | `GET /v1/tenants?status=active\|inactive\|all` | Authenticated (`status!=active` needs staff) | Omitted | Powers `optimi_tenants` data source |
| Read tenant | `GET /v1/tenants/{tenantId}` | Authenticated + reach | Omitted | Powers `optimi_tenant` resource/data source |
| Create tenant | `POST /v1/tenants` | `platform:admin:access` + global reach | Omitted | Body: `slug`, `displayName`, optional `kind` (`customer`\|`operator`), `plan`, `authOrgId` |
| Update tenant | `PATCH /v1/tenants/{tenantId}` | `platform:admin:access` + tenant reach | Omitted | Body: `displayName`, `active`, `archiveRetentionDays` |
| Subscriptions | `GET/POST /v1/subscriptions`, `PATCH /v1/subscriptions/{subscriptionId}` | `billing:customer:read` / `manage` | Required | Manages tenant plan |
| Entitlements | `GET /v1/entitlements`, `PATCH /v1/entitlements/{name}` | `billing:customer:read` / `manage` | Required | Body: `enabled`, `limits`, `inherit` |

**Design decision required before shipping `optimi_tenant`:** Platform has no `DELETE /v1/tenants/{tenantId}` route. `optimi_tenant` `Delete` should either deactivate the tenant (`PATCH` with `active: false`) when `deactivate_on_destroy = true` (recommended default) or remove only from Terraform state when configured otherwise.

### 3.2 RBAC: Scopes And Roles (Installation-Wide)

| Capability | Platform Endpoint | Scope / Reach | `X-Optimi-Tenant` | Notes |
| --- | --- | --- | --- | --- |
| List scopes | `GET /v1/scopes` | `platform:admin:access` + config reach | **Must omit** | Returns `name`, `description`, `audience` (`staff`\|`any`) |
| List roles | `GET /v1/roles` | Authenticated (staff sees all; customer sees customer roles) | Omitted | No `GET /v1/roles/{name}` route; read by scanning `GET /v1/roles` |
| Create role | `POST /v1/roles` | `platform:admin:access` + config reach | **Must omit** | Body: `name`, `kind` (`staff`\|`customer`), `label`, `description`, `scopes`, `reason` |
| Replace role | `PUT /v1/roles/{name}` | `platform:admin:access` + config reach | **Must omit** | Body: `label`, `description` (required, even if `""`), `scopes`, `expectedVersion`, `reason` |
| Delete role | `DELETE /v1/roles/{name}?reason=...` | `platform:admin:access` + config reach | **Must omit** | Fails with `409 role_in_use` if assigned or referenced by an open invitation |

Important behaviors to handle in `optimi_role`:

- `name` and `kind` are immutable (`RequiresReplace`).
- `scopes` should be modeled as `types.SetType` (order-independent; Platform returns scopes sorted).
- `version` is `Computed: true` and sent as `expectedVersion` on `PUT`.
- Built-in roles (`builtin: true`) cannot be updated or deleted (`409 role_builtin`).

### 3.3 RBAC: Tenant Members And Feature Overrides (Tenant-Scoped)

| Capability | Platform Endpoint | Scope / Reach | `X-Optimi-Tenant` | Notes |
| --- | --- | --- | --- | --- |
| List members | `GET /v1/members?limit=...&includeStaff=...` | `tenancy:members:read` | Required | `includeStaff` requires staff role |
| Get member | `GET /v1/members/{memberId}` | `tenancy:members:read` | Required | Returns `id`, `userId`, `email`, `displayName`, `origin`, `roles`, `status`, `active`, `featureOverrides` |
| Update member | `PATCH /v1/members/{memberId}` | `tenancy:members:manage` | Required | Body: `displayName`, `active`, `roles`; enforces `last_admin` and `role_not_grantable` |
| Remove member | `DELETE /v1/members/{memberId}` | `tenancy:members:manage` | Required | Atomically revokes member's tenant roles; enforces `last_admin` |
| Grant role | `PUT /v1/members/{memberId}/roles/{role}` | `tenancy:members:manage` | Required | Granular role grant |
| Revoke role | `DELETE /v1/members/{memberId}/roles/{role}` | `tenancy:members:manage` | Required | Granular role revoke; enforces `last_admin` |
| Feature catalog | `GET /v1/features` | Authenticated | Omitted | Installation feature catalog |
| Member features | `GET /v1/members/{memberId}/features` | `tenancy:members:read` | Required | Lists effective access & overrides |
| Set feature override | `PUT /v1/members/{memberId}/features/{feature}` | `tenancy:members:manage` | Required | Body: `{ "access": "inherit" \| "allow" \| "deny" }` (`inherit` resets override on Destroy) |

### 3.4 RBAC: Platform Directory & Staff Access (Installation-Wide)

| Capability | Platform Endpoint | Scope / Reach | `X-Optimi-Tenant` | Notes |
| --- | --- | --- | --- | --- |
| List users | `GET /v1/platform/users` | `platform:admin:access` + global reach | Omitted | Supports `search`, `access`, `role`, `status`, `tenantId`, `cursor`, `limit` |
| Get user | `GET /v1/platform/users/{userId}` | `platform:admin:access` + global reach | Omitted | Returns `accessVersion`, `active`, `staffRoles`, `memberships` |
| Patch user | `PATCH /v1/platform/users/{userId}` | `platform:admin:access` + global reach | Omitted | Body: `expectedVersion`, `active`, `staffRoles`, `staffTenantIds`, `reason` (3–500 chars) |

### 3.5 Invitations (Tenant-Scoped And Platform-Wide)

- Tenant invitations: `GET/POST /v1/invitations`, `PATCH /v1/invitations/{invitationId}`, `POST /v1/invitations/{invitationId}/revoke` (`X-Optimi-Tenant` required; `Idempotency-Key` header on `POST`; `expectedGeneration` on `PATCH`).
- Platform invitations: `GET/POST /v1/platform/invitations`, `PATCH /v1/platform/invitations/{invitationId}`, `POST /v1/platform/invitations/{invitationId}/revoke` (no `X-Optimi-Tenant`).

## 4. Phased Implementation Roadmap

1. **Phase 0 — Foundation (complete):** Repository structure, `AGENTS.md`, `README.md`, `internal/client` core HTTP & RFC 7807 error handling, `internal/provider` config & schema scaffold, CI & release workflows.
2. **Phase 1 — RBAC Catalog:** `optimi_scopes` data source, `optimi_roles` data source, `optimi_role` resource with unit & acceptance tests.
3. **Phase 2 — Tenants & Entitlements:** `optimi_tenants` data source, `optimi_tenant` resource & data source, `optimi_tenant_subscription`, `optimi_tenant_entitlement`.
4. **Phase 3 — Memberships & Staff Directory:** `optimi_member`, `optimi_member_role`, `optimi_member_feature`, `optimi_platform_user` (staff roles + staff tenant access).
5. **Phase 4 — Invitations & Provider Docs:** `optimi_invitation`, `optimi_platform_invitation`, automated registry documentation generation (`tfplugindocs`), and end-to-end acceptance tests against the Platform QA stack.
