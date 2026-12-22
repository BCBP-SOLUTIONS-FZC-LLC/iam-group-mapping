# group-mapping-jit-config

System of record for `group_dept_role_mappings`, `group_tenant_role_mappings`, and `group_dept_mappings` — the config that maps an IdP (Keycloak) group name to a department/role for a tenant, used to just-in-time (JIT) resolve a caller's groups into department/role assignments at login/token-issuance time.

## Mental model

This service answers one question: **"given these IdP group names, what departments/roles do they map to for this tenant?"** It never stores memberships and never makes an authorization decision itself — another service calls the internal resolution endpoint (GM-I1) and applies the result.

Tenant admins configure the mapping through six `GET`/`PUT` endpoints (GM-1..GM-6). Every `PUT` is a **full-replacement reconcile**: the request body is the complete desired state for that tenant and mapping type, and the service computes the minimal insert/delete diff against what's currently stored — omitting a row deletes it. Re-submitting the same body twice is a no-op the second time.

The service consumes two events: `TenantMembershipsPurged` (cascade-deletes a tenant's mappings when the tenant leaves the platform) and `DepartmentCatalogChanged` (invalidates the `gm:departments` cache so GM-4 validates against fresh catalog data — optional, only when `CATALOG_SQS_QUEUE_URL` is set). It publishes **zero** events — there is no event outbox and no SNS/EventBridge producer anywhere in this codebase. (Its one outbox, platform-audit's `pending_audit_entries`, carries Audit Log entries only — see [Storage and messaging](#storage-and-messaging).)

## Why this service exists

Department/role mapping-by-group is configuration that changes rarely but is read on a hot path (every login, via GM-I1) — so it's split out from whatever owns group *membership* itself, cached aggressively (Valkey, cache-aside), and kept small and RLS-isolated per tenant rather than folded into a larger, more general-purpose service.

## API overview

Base path for tenant-admin endpoints: `/api/v1/tenants/{id}/group-mappings`. `{id}` is the tenant UUID. All six require the `tenant_admin` or `tenant_owner` role (RBAC via `platform-gincommon`, JWT already validated upstream by the gateway).

### Department-role mappings (GM-1 / GM-2)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/department-roles` | List every `group → role_code` mapping for the tenant (one role per `keycloak_group_name`) |
| `PUT` | `/department-roles` | Full-replacement reconcile. `role_code` ∈ `preparator`, `reviewer`, `approver` |

### Department mappings (GM-3 / GM-4)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/departments` | List every `group → department_id` mapping for the tenant (a group may map to more than one department) |
| `PUT` | `/departments` | Full-replacement reconcile. Every `department_id` (a Catalog Service department UUID) is validated against the Catalog Service (cache-aside, `gm:departments`, 600s TTL) before the write — an inactive or unknown id fails the whole request with `DEPARTMENT_NOT_IN_CATALOG` (422) |

### Tenant-role mappings (GM-5 / GM-6)

| Method | Path | Purpose |
|---|---|---|
| `PUT` | `/tenant-roles` | Full-replacement reconcile. Body carries `role_id` (UUID from the Catalog `/api/v1/internal/roles` list) instead of a fixed enum — ADR-0009 (Option C, dynamic tenant-level roles). Platform defaults include `tenant_owner`, `tenant_admin`, `tender_admin`, `director`, `managing_director`; tenants may add their own. **`member` is always rejected** (`INVALID_ROLE`, 400): its Catalog UUID cannot be assigned via a group mapping. Group mappings follow the same authorization rules as direct role assignments: only a `tenant_owner` may add, change, or remove a `tenant_owner` mapping — a `tenant_admin` must leave every `tenant_owner` mapping exactly as it is (`403 ROLE_ASSIGNMENT_FORBIDDEN`), since each PUT is a full replacement |
| `GET` | `/tenant-roles` | List every `group → tenant_role` mapping for the tenant |

### Internal JIT resolution (GM-I1)

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/internal/tenants/{id}/group-resolution` | Served **only** on `INTERNAL_HTTP_PORT` (default `8081`) — `HTTP_PORT` does not serve `/internal/*`. mTLS-only, no RBAC (tenant isolation is enforced by RLS alone). Body: `{"groups": [...]}` (required, **≤ 1000 names** — callers MUST truncate before sending; a body with >1000 names returns `400 INVALID_REQUEST`). Returns the subset of the tenant's configured mappings whose `keycloak_group_name` matches (case-insensitively, by `domain.GroupKey`) one of the supplied names — all three tables read in one transaction on one pooled connection, always a live read, deliberately never cached (see [ARCHITECTURE.md § Cache strategy](ARCHITECTURE.md#cache-strategy)). **SLO: ≤50ms p99, ≤200ms p99.9** (live Postgres read; no cache layer on this path). |

### Infra (unauthenticated)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/healthz` | Liveness — never inspects dependencies (`HTTP_PORT` only, like `/readyz` and the docs surface) |
| `GET` | `/readyz` | Readiness — 503 only if Postgres is unreachable; Valkey/Catalog failures report `"degraded"` with a 200 |
| `GET` | `/metrics` | Prometheus exposition, on a **separate** port (`METRICS_PORT`, default `9090`) |

### Docs surface

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/`, `/docs` | Landing page linking every doc surface below |
| `GET` | `/swagger/*any` | Interactive Swagger UI (BCBP dark theme), generated from handler annotations via `make swag` — the only REST API doc surface |
| `GET` | `/asyncapi` | Browsable AsyncAPI event catalog (same theme), grouped into Published/Consumed Messages — only Consumed has content (the two events this service consumes) |
| `GET` | `/asyncapi.yaml` | Raw AsyncAPI 3.0 spec |

Outside production the docs surface is always on; in production it's off by default (`DOCS_ENABLED=true` to enable) and must then be gated behind `Authorization: Bearer <DOCS_AUTH_TOKEN>` (startup refuses `DOCS_ENABLED=true` without it).

## Input validation

| Field | Rule |
|---|---|
| `mappings` (GM-2/GM-4/GM-5 body) | Required — a missing, misspelled, or `null` key is `400` (send an explicit `[]` to clear); at most 500 entries. Unknown fields are ignored (so GET DTOs can be round-tripped) |
| `keycloak_group_name` | Required, non-empty after trimming; stored trimmed. Duplicates within one body are rejected case-insensitively (`400`) |
| `department_id` (GM-3/GM-4 only) | Required, a valid UUID; must also exist and be active in the Catalog Service |
| `role_code` (dept role) | Must be one of `preparator`, `reviewer`, `approver` |
| `role_id` (tenant role) | UUID from the Catalog roles feed — must be a known, active role; `member` equivalent is always rejected with `INVALID_ROLE` |

Every error is an RFC 9457 problem whose `errorCode` is stable and UPPER_SNAKE. Business codes — `INVALID_ROLE` (400), `INVALID_REQUEST` (400), `ROLE_ASSIGNMENT_FORBIDDEN` (403 — a non-owner changed a `tenant_owner` mapping), `MAPPING_CONFLICT` (409 — a concurrent write to the same tenant+table; retryable), `DEPARTMENT_NOT_IN_CATALOG` (422), `CATALOG_SERVICE_UNAVAILABLE` / `DB_UNAVAILABLE` / `REQUEST_TIMEOUT` (503), `CLIENT_CLOSED_REQUEST` (499 — the client canceled; never a 500) — are the `internal/core/domain/errors.go` codes uppercased, each registered once with `problem.MustType` in `internal/adapter/inbound/http/errors.go` (`domainTypes`), with the domain message as `detail`. Everything else uses the `platform-gincommon/v2` types: `VALIDATION_FAILED` (400, body binding via `gincommon.ShouldBindJSON`, with `validationErrors`), `PAYLOAD_TOO_LARGE` (413), `UNAUTHORIZED`, `FORBIDDEN`, `NOT_FOUND`, `METHOD_NOT_ALLOWED`, `UNSUPPORTED_MEDIA_TYPE`, `INTERNAL_ERROR` (500, no detail).

```json
{
  "type": "https://errors.company.com/iam-group-mapping/department-not-in-catalog",
  "title": "Department Not In Catalog",
  "status": 422,
  "detail": "department(s) not found or inactive in catalog: 6f1c…",
  "instance": "/api/v1/tenants/018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e/group-mappings/departments",
  "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
  "errorCode": "DEPARTMENT_NOT_IN_CATALOG",
  "tenantId": "018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e",
  "timestamp": "2026-10-16T12:00:00Z"
}
```

All error responses use `Content-Type: application/problem+json` (RFC 9457). Clients branch on `status` and `errorCode`, never on `title`/`detail` text; `traceId` and `tenantId` aid correlation.

### Notable validation rules

| Rule | Enforcement |
|---|---|
| `tenant_id` in the `:id` path parameter is never trusted for authorization on its own | `requireOwnTenant` middleware (`router.go`) requires it to equal the gateway-verified `X-Tenant-Id` before RLS ever binds a GUC — a mismatch is `403 forbidden`, not distinguishable from a plain role failure |
| A tenant-role reconcile (GM-5) can never assign `member` | `chk_gtrm_no_member` CHECK, backstopped by service-layer validation (`400`/`422 INVALID_ROLE`) — every tenant member already holds `member` implicitly, so mapping a group to it would be meaningless |
| A department mapping (GM-4) can never reference an unknown or inactive department | Every `department_id` is validated against the Catalog Service (cache-aside, `gm:departments`) before the write; any invalid id fails the **whole** request, not just that row |
| Concurrent `PUT`s for the same tenant and mapping type never race | A transaction-scoped advisory lock per tenant+table (`pg_advisory_xact_lock`) serializes them — including a tenant's first PUT, when there are no rows to lock. The second writer waits up to `PG_LOCK_TIMEOUT` (3s), then gets `409 MAPPING_CONFLICT` (as does a deadlock/serialization failure that exhausted the write retries) |
| A group name is unique per tenant regardless of case | `0001_init`'s unique `(tenant_id, group_key[, department_id])` indexes, where `group_key` is computed in Go by `domain.GroupKey` (NFC + Unicode case folding — never Postgres `lower()`, whose result depends on `LC_CTYPE`) — `Admins` and `admins` are the same group, matching GM-I1's case-insensitive resolution |
| Full-replacement, not merge | A `PUT` body is the tenant's complete desired state; omitting a row deletes it. Re-submitting the same body twice is a no-op the second time (`Reconcile` returns an empty insert/delete set) |
| No optimistic locking | `record_version` exists purely as an audit column (bumped by the `touch_row()` trigger) — there is no `If-Match`/version check, since every write is a full-replacement reconcile, not a targeted row edit (the only 409 is `mapping_conflict` above) |

## Architecture

Clean Architecture / ports & adapters: `internal/core/domain` (entities, the generic `Reconcile[T any]` diff algorithm, domain errors) ← `internal/core/port` (interfaces) ← `internal/core/service` (`GroupMappingService`, `OffboardingService`) ← `internal/adapter/{inbound,outbound}` ← `cmd/group-mapping` (composition root). Enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`).

Full design — request/write/event-consumer flows, RLS + GUC injection, cache strategy, observability, threat model — lives in **[ARCHITECTURE.md](ARCHITECTURE.md)**.

### Dependency rules (enforced by `go-arch-lint` in CI)

| Component | May depend on |
|---|---|
| `domain` | Nothing internal |
| `port` | `domain` only |
| `service` | `domain`, `port`, `observability` |
| `observability` | Nothing internal (instrumentation only) |
| `adapters_inbound` (http/consumer) | `service`, `port`, `domain`, `observability`, `docs_swagger`, `api` |
| `adapters_outbound` (postgres/valkey/catalogclient) | `port`, `domain` |
| `docs_swagger` / `api` | Nothing internal (pure generated/embedded assets) |
| `cmd` (`cmd/group-mapping`) | Everything above |

`.go-arch-lint.yml` runs with `deepScan: false` — import-level checks only, so composition-root wiring in `main.go` (passing an outbound adapter into a service constructor) doesn't itself count as a cross-layer dependency. Verify locally with `bash .github/scripts/arch-lint.sh`.

### Storage and messaging

- **PostgreSQL**, three tenant-scoped tables with `FORCE ROW LEVEL SECURITY`, fail-closed on a missing tenant GUC, safe under PgBouncer-style transaction pooling. A fourth table, `processed_events`, is a global (non-tenant-scoped) idempotency ledger with no RLS policy; its schema is owned by platform-events' inbox (`inbox.ApplySchema`, applied by `RunMigrations` before `0001_init`, which only grants on it). A fifth, `pending_audit_entries`, is platform-audit's outbox: created by `auditoutbox.ApplySchema` (tracked in `platform_audit_schema_migrations`, run after the inbox schema and before this service's migrations); this service's `0002_audit_outbox` adds `ENABLE` + `FORCE` RLS, the same `tenant_isolation` policy as the mapping tables, and the grants.
- **Valkey**, cache-aside for the tenant-admin read snapshot backing GM-1/GM-3/GM-6 (`gm:mappings:{tenant}:local`, 120s TTL — GM-I1's JIT resolution deliberately never reads or populates this) and the Catalog Service's department list (`gm:departments`, 600s TTL).
- **AWS SQS**: consumes `TenantMembershipsPurged` from `tenant-lifecycle-groupmap-q`. Its DLQ (`tenant-lifecycle-groupmap-q-dlq`, `maxReceiveCount=5`, 14-day retention) catches messages that fail repeatedly: platform-events forwards the 5th delivery there (`events.WithDLQForwarding`), and also any body that is not a valid event envelope, which is no longer deleted and lost. The consumer also forwards permanent rejects there on first delivery, with a `DLQReason` attribute: a `data` payload that fails the embedded schema, a malformed envelope, a tenant mismatch, or a stale purge. Optionally also consumes `DepartmentCatalogChanged` from `catalog-groupmap-q` (when `CATALOG_SQS_QUEUE_URL` is set) to invalidate `gm:departments` on department changes — no DLQ, no inbox dedup.
- **Catalog Service**, HTTP, for GM-4 department validation only.
- **Audit Log Service**, HTTP (AL-5), through `platform-audit` v0.1.0 in outbox mode. GM-2/GM-4/GM-5 and the `TenantMembershipsPurged` cascade enqueue their entry into the library-owned `pending_audit_entries` table inside the write's own `withTenantTx` transaction (`internal/adapter/outbound/postgres/audit.go`), so an entry exists if and only if the write commits. The in-process `auditoutbox.Runner`, on its own pool as the `NOBYPASSRLS` role `group_mapping_audit_drainer` (`AUDIT_DRAINER_DATABASE_URL`), delivers them with retries. An Audit Log outage only grows the backlog; it never blocks or rolls back a mapping write. Empty `AUDIT_LOG_BASE_URL` disables delivery (entries queue). This is an audit outbox, not an event outbox — the service still publishes zero events.

### Shared library dependencies

Real private `github.com/BCBP-SOLUTIONS-FZC-LLC` Go modules, pinned in `go.mod` with no `replace` directives: `platform-gincommon/v2` v2.1.0 (tenant identity/RBAC, the full HTTP observability bundle — panic recovery, request-id, OTel tracing, Prometheus `platform_http_*` metrics, structured request logging, the 15s request timeout (`Config.RequestTimeout`) — via `gincommon.ObservabilityMiddlewares`, tracing SDK bootstrap via `gincommon.InitTracingWithConfig`, the shared metrics registerer and collector constructors, and the shared Zap-backed logger via `pkg/logger.NewLogger`, threaded through every layer of this service, and RFC 9457 Problem Details error responses (`application/problem+json`)), `platform-pgcommon/v2` v2.0.2 (`ConfigFromEnv`/`NewPool` for DSN assembly and pool config, `RunInTx`/`RunInTxWithRetryOpts`/`WithGUCSet` — the only way any tenant-scoped query binds `app.tenant_id`, wrapped by `internal/adapter/outbound/postgres.withTenantTx` — per-query OTel spans via `Config.Tracer`, `platform_db_*` metrics via `pgmetrics.InitWithIdentity`, slow-query logging via `Config.Logger`, and `pkg/migrate.Runner` for this service's own embedded schema migration), `platform-events/v2` v2.2.1 (SQS consumer framework and DLQ forwarding — `pkg/events`, `WithDLQForwarding` for malformed bodies and last deliveries, the `DLQPublisher` that forwards permanent rejects, the `pkg/inbox` dedup ledger behind `processed_events`, `WithRetryBackoff` for exponential back-off on redelivery, plus `events.InitMetrics` for its own consume-side Prometheus metrics; no outbox usage — this service publishes zero events), `platform-audit` v0.1.0 (outbox mode: `auditoutbox.ApplySchema`/`CheckEnqueueAccess`/`Enqueuer`/`Runner`, `pkg/config` for the `AUDIT_*` variables, `audit.InitMetrics` for `platform_audit_*`, `audittest` in tests, and the `audittypecheck` tool behind `make audit-typecheck`). `go mod download` needs read access to that private org (see the Dockerfile's `go_private_token` build secret; Dependabot is currently disabled, `.github/dependabot.yml.disabled`).

## Integrating with other services

### 1. Prerequisites

`/api/v1/tenants/:id/group-mappings/*` (GM-1..GM-6) requires a gateway-validated `x-tenant-id`/`x-user-id`/`x-tenant-roles` — there is no JWT parsing in this service, the gateway has already done it. `/internal/tenants/:id/group-resolution` (GM-I1) requires no headers and no RBAC at all — it must run on the internal service mesh (mTLS + NetworkPolicy); the network boundary is its only trust boundary.

### 2. Org & Membership — the only caller and the only offboarding event producer

| Direction | Call | Notes |
|---|---|---|
| Org & Membership (I-10) → this | `POST /internal/tenants/:id/group-resolution` (GM-I1) | JIT resolution on a SAML/OIDC group-claim login. Fails open on Org & Membership's side — a resolution-call failure defers a login's *new* group grant, it never blocks the login itself |
| Org & Membership → events → this | `TenantMembershipsPurged` on `tenant-lifecycle-groupmap-q` | Tenant offboarding — cascades a delete across all three mapping tables. Core may publish it Glue-encoded (`dataschema` set); the consumer's registry-free `GlueDecodeCodec` strips the header before `Handle` |

Org & Membership is this service's **only** caller of any kind and its **only** offboarding event producer. iam-catalog-admin also produces `DepartmentCatalogChanged` events on `catalog-groupmap-q` (consumed optionally when `CATALOG_SQS_QUEUE_URL` is set), and the Audit Log service receives AL-5 entries from the platform-audit outbox runner (when `AUDIT_LOG_BASE_URL` is set). There is no other inbound relationship in this codebase.

#### GM-I1 caller contract (for the calling team)

**Endpoint:** `POST http://<release>.<ns>.svc.cluster.local:8081/internal/tenants/{tenant_id}/group-resolution`

- Use port **8081** (`INTERNAL_HTTP_PORT`). Port 8080 answers 404 for `/internal/*`.
- Set `Content-Type: application/json`.
- No identity headers are needed.

**Request:** `{"groups": ["<IdP group name>", ...]}`
- `groups` is required and holds 1–1000 items. Names are trimmed and
  NFC-normalized, and matched case-insensitively (Unicode case folding).
- Blank names and names longer than 255 bytes are ignored.
- An empty list after normalization returns empty results.

**Response (200):** all three arrays are always present, `[]` when empty:
```json
{
  "dept_mappings":        [{"id": "…", "tenant_id": "…", "keycloak_group_name": "…", "department_id": "…", "record_version": 1, "created_at": "…", "updated_at": "…"}],
  "dept_role_mappings":   [{"id": "…", "tenant_id": "…", "keycloak_group_name": "…", "role_code": "preparator|reviewer|approver", "record_version": 1, "created_at": "…", "updated_at": "…"}],
  "tenant_role_mappings": [{"id": "…", "tenant_id": "…", "keycloak_group_name": "…", "role_id": "<uuid>", "role_name": "tenant_owner|tenant_admin|tender_admin|<custom>", "record_version": 1, "created_at": "…", "updated_at": "…"}]
}
```

**Errors:** `400 INVALID_REQUEST` (malformed tenant UUID), `400 VALIDATION_FAILED`
(malformed body, missing `groups`, over 1000 groups),
`503 DB_UNAVAILABLE` / `REQUEST_TIMEOUT` (server-side; retry with backoff),
`404` (wrong port or path). Results are never cached, so a mapping change
is visible on the next call. Keep the caller's own timeout at or above 1s,
and **fail open**: defer the new grants, don't block the login.

**What the caller must set up** (the chart enforces its side):
1. The caller's pods must be **Istio-injected**. Port 8081 is STRICT mTLS,
   and a plaintext caller is rejected.
2. Give this team the caller's SPIFFE principal
   (`cluster.local/ns/<caller-ns>/sa/<caller-sa>`). It goes in
   `mesh.authorizationPolicy.internalCallerPrincipals`.
3. The caller's namespace and pod labels must match
   `networkPolicy.internalCallers`, and the caller's own egress policy must
   allow TCP 8081 to this service.

**This service's own identity**, for peers that authorize it (e.g. the
Catalog Service): `cluster.local/ns/<ns>/sa/iam-group-mapping`. The chart sets
`serviceAccount.name: iam-group-mapping` explicitly (in `values.yaml` and
`values-production.yaml`), because Audit Log admits AL-5 calls only from
`cluster.local/ns/iam/sa/iam-group-mapping`; a release-derived name would get
`403` on every audit delivery.

### 3. Catalog Service — GM-4 department validation only

`ValidateDepartments` over HTTP, cache-aside via `gm:departments` (600s TTL). This is the only service a request ever calls synchronously — GM-1/GM-2/GM-3/GM-5/GM-6 and GM-I1 never call any other service. (The only other outbound HTTP is the platform-audit outbox runner's AL-5 delivery to Audit Log, which runs in the background, never on a request path.) Fails closed: a cold cache plus an unreachable Catalog Service rejects the whole GM-4 write with `503 CATALOG_SERVICE_UNAVAILABLE` rather than allowing an unvalidated department id through.

### 4. Handling errors

Every non-2xx response is an RFC 9457 Problem Details object (`Content-Type: application/problem+json`) as shown above. See `docs/lld/iam-lld-group-mapping-jit-config-service.md` §17 for the complete error taxonomy.

### 5. Rate limits

- **Gateway:** in production, a per-tenant budget on `/api/v1`, one bucket per
  verified `x-tenant-id` (`ingress.securityPolicy.rateLimit`, an Envoy Gateway
  global rate limit, required under `strictProduction`).
- **In-process:** tenant-admin writes are capped at `WRITE_CONCURRENCY`
  concurrent reconciles per pod (default 4). Writes beyond that wait without
  holding a database connection, so writes can never exhaust the pool that
  GM-I1 needs.
- **GM-I1:** no per-caller limit. It is mesh-only with one caller, and is
  bounded per call (1000 groups, 5s statement timeout).

### 6. Background jobs you may observe

There is **no CronJob** in this service's Helm chart. The only periodic work — pruning `processed_events` past its 8-day retention — runs as an in-process goroutine (`runProcessedEventsCleanup`, `cmd/group-mapping/main.go`) once shortly after startup (after up to 1 minute of jitter) and then on an hourly ticker inside the same pod as the HTTP server and the SQS consumer, not as a separately-scheduled job. The pod also runs platform-audit's outbox runner (`auditoutbox.Runner`) in-process, delivering `pending_audit_entries` to Audit Log; it is not started when `AUDIT_DRAINER_DATABASE_URL` is unset.

## Local development

### Prerequisites

- Go 1.26.10+ (matches `go.mod`)
- Docker (required for Postgres/Valkey integration+RLS tests via `testcontainers-go`, and for the floci SQS emulator)
- `golangci-lint`, `swag`, and `govulncheck` are managed as Go tools — no separate install needed

### Setup

```bash
git clone <this-repo>
cd iam-group-mapping
make setup       # copies .env.example -> .env, installs .githooks/pre-commit + pre-push
make docker-up   # start PostgreSQL + Valkey + floci + floci-ui
make run          # start the service on HTTP_PORT (8085 via .env.example, 8080 default; sources .env automatically;
                  # migrations run in-process at startup, see "Migrations" below)
```

### Common commands

Run `make help` for the full, current list. The most-used ones:

```bash
make test-unit         # unit tests only, no Docker required
make test              # unit + integration + rls, in parallel (requires Docker)
make test-e2e           # end-to-end HTTP-stack tests (requires Docker)
make race               # all four suites with -race (requires Docker)
make lint               # golangci-lint (via go tool)
make arch-lint          # go-arch-lint layer boundaries (.go-arch-lint.yml)
make ci                 # tidy + fmt-check + vet + lint + arch-lint + test-ci + build — the core of CI, not all of it
make swag                # regenerate docs/swagger/ from handler annotations
make metrics-check       # metrics inventory vs registry mirror, and docs/observability/metric-registry.md freshness
make metrics-inventory   # regenerate docs/observability/metric-registry.md (never hand-edit it)
make docs-serve          # run the service and print every doc URL
```

### Running a single test

```bash
go test ./internal/core/service/... -run TestReplaceDeptRoleMappings -v
go test ./test/rls/... -tags=rls -run TestRLS_NoGUCLeakageAcrossPooledConnection -v
```

### Calling the API locally

```bash
# After make docker-up and make run (HTTP_PORT=8085 from .env.example):
curl -H "X-Tenant-Id: <tenant-uuid>" -H "X-User-Id: <user-uuid>" -H "X-Tenant-Roles: tenant_admin" \
  http://localhost:8085/api/v1/tenants/<tenant-uuid>/group-mappings/department-roles

curl -X PUT -H "X-Tenant-Id: <tenant-uuid>" -H "X-User-Id: <user-uuid>" -H "X-Tenant-Roles: tenant_admin" \
  -H "Content-Type: application/json" \
  -d '{"mappings":[{"keycloak_group_name":"finance-approvers","role_code":"approver"}]}' \
  http://localhost:8085/api/v1/tenants/<tenant-uuid>/group-mappings/department-roles

# GM-I1 — internal JIT resolution, on INTERNAL_HTTP_PORT (8081), not HTTP_PORT
# (normally called only by Org & Membership, over the mesh):
curl -X POST -H "Content-Type: application/json" \
  -d '{"groups":["finance-approvers"]}' \
  http://localhost:8081/internal/tenants/<tenant-uuid>/group-resolution
```

### Developer tools

Interactive Swagger UI (custom BCBP theme, Try-it-out) is served at `/swagger/*any`, and a browsable AsyncAPI event catalog at `/asyncapi`, both gated the same way as the docs surface (§ API overview above).

```bash
make docs-serve   # runs the service and prints every doc URL
open http://localhost:8085/swagger/index.html
```

## Testing domain events locally

This service is **receive-only** — there is no event outbox and nothing to publish (the audit outbox delivers to Audit Log over HTTP, not to the event bus), so unlike a producing sibling service there is no SNS topic to provision and no publish pipeline to trace. What you can exercise locally is the **inbound** `TenantMembershipsPurged` cascade, end to end against a real SQS queue.

### Step 1 — Start infrastructure

```bash
make docker-up
```

`scripts/init-floci.sh` runs automatically as floci's ready-hook and provisions `tenant-lifecycle-groupmap-q` plus its DLQ `tenant-lifecycle-groupmap-q-dlq` (`maxReceiveCount=5`). Only SQS is provisioned — this service never publishes, so there are no SNS topics or Glue schemas to create. floci's healthcheck waits for the queue itself, so once `docker compose ps` shows `floci` healthy the queue exists.

floci is reachable from the host at `http://localhost:4568` (the value of `AWS_ENDPOINT_URL` / `SQS_QUEUE_URL` in `.env.example`) and from other containers at `http://floci:4566`. The `-compat` image bundles the `aws` CLI, so every command below runs inside the container with no local AWS CLI install needed. Always pass `--region us-east-1` — floci treats region as an isolation boundary.

### Step 2 — Verify the queue exists

```bash
docker compose exec floci aws --region us-east-1 sqs list-queues
docker compose exec floci aws --region us-east-1 sqs get-queue-attributes \
  --queue-url http://floci:4566/000000000000/tenant-lifecycle-groupmap-q \
  --attribute-names RedrivePolicy ApproximateNumberOfMessages
```

### Step 2b — Browse queues in the browser (floci-ui)

`make docker-up` also starts **floci-ui**, a web console for floci, at **http://localhost:4501** (host `4501`, not `4500`, so it coexists with `iam-org-membership`'s floci-ui):

1. Open **http://localhost:4501** → sidebar → **Integration → SQS**. You'll see `tenant-lifecycle-groupmap-q` and `tenant-lifecycle-groupmap-q-dlq`, each with a **Messages** column.
2. Send a message (Step 3) with the service **stopped** — the count on `tenant-lifecycle-groupmap-q` goes to `1`. Start `make run` and refresh — it drops back to `0` once the consumer processes and deletes it.
3. A message that keeps failing shows up on `tenant-lifecycle-groupmap-q-dlq` after its 5th delivery.

floci-ui shows queue metadata (message counts, ARN, retention, redrive policy) only — it has no message-body browser yet, so use Step 3b to read a payload.

### Step 3 — Send a message and watch the cascade

```bash
make run
# in another shell:
docker compose exec floci aws --region us-east-1 sqs send-message \
  --queue-url http://floci:4566/000000000000/tenant-lifecycle-groupmap-q \
  --message-body '{"id":"018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e","type":"TenantMembershipsPurged","source":"iam-org-membership","specversion":"1","tenant_id":"<tenant-uuid>","time":"2026-08-14T03:15:00Z","data":{"tenant_id":"<tenant-uuid>"}}'
```

Use the real `platform-events` `Envelope[T]` field names — `id`/`type`/`tenant_id`/`time` — not a made-up shape (`api/asyncapi.yaml`, `components/schemas/PlatformEventsEnvelope`). Include `data` with at least `{"tenant_id": "<same tenant>"}`: the consumer validates `data` against the embedded schema, and a message without it is forwarded to the DLQ as `schema_violation`. Set `time` to something recent (or omit it): an envelope older than 8 days (the `processed_events` retention) is refused and ends in the DLQ rather than replayed, and a fixed example timestamp eventually crosses that line. Confirm the cascade ran:

```bash
docker compose exec postgres psql -U group_mapping -d group_mapping -c \
  "SELECT count(*) FROM group_dept_role_mappings WHERE tenant_id = '<tenant-uuid>';"
# and against the idempotency ledger:
docker compose exec postgres psql -U group_mapping -d group_mapping -c \
  "SELECT event_id, consumer, processed_at FROM processed_events ORDER BY processed_at DESC LIMIT 5;"
```

### Step 3b — Read a message body (CLI)

With the service stopped (otherwise the consumer deletes it first), peek at a message without consuming it — `--visibility-timeout 0` returns it to the queue immediately:

```bash
docker compose exec floci aws --region us-east-1 sqs receive-message \
  --queue-url http://floci:4566/000000000000/tenant-lifecycle-groupmap-q \
  --attribute-names All --visibility-timeout 0 \
  | jq '.Messages[].Body | fromjson'
```

Inspect or drain the DLQ the same way:

```bash
docker compose exec floci aws --region us-east-1 sqs receive-message \
  --queue-url http://floci:4566/000000000000/tenant-lifecycle-groupmap-q-dlq \
  --attribute-names All --visibility-timeout 0
docker compose exec floci aws --region us-east-1 sqs purge-queue \
  --queue-url http://floci:4566/000000000000/tenant-lifecycle-groupmap-q-dlq
```

### Troubleshooting events

| Symptom | Likely cause | Fix |
|---|---|---|
| Message never disappears from the queue | The consumer errored (check logs) — a non-nil error leaves the message for redelivery | Fix the underlying error; on the 5th delivery `DeadLetterHandler` logs `message exhausted retries` and platform-events forwards the message to `tenant-lifecycle-groupmap-q-dlq` (SQS's redrive is the backstop if that forward fails) |
| A message with `dataschema` set always fails with a codec decode error | The consumer was built without `events.WithConsumerCodec(events.GlueDecodeCodec{})` | Build the consumer with `consumer.Options(...)` — it includes the decoder |
| A test purge lands in the DLQ at once with `DLQReason=schema_violation` | Its `data` is missing or has no `tenant_id` | Send `data: {"tenant_id": "<envelope tenant_id>"}`; see `make extract-schemas` for the schema |
| Startup fails with `build consumer pipeline: resolve the DLQ of ...` | The queue has no `RedrivePolicy`, or it is malformed (`ErrDLQNotConfigured` / `ErrDLQInvalidRedrivePolicy`) | Configure the redrive policy (`deploy/iam/`). A transient lookup error (e.g. missing `sqs:GetQueueAttributes`, throttling) only logs `DLQ not resolved at startup` and the DLQ is resolved again on the first forward |
| Mappings still present after a successful-looking send | Wrong field names in `--message-body` (e.g. `event_id`/`event_type`/`occurred_at` instead of `id`/`type`/`tenant_id`/`time`) | `offboarding_consumer.go` validates `Type`/`ID`/`TenantID` up front and errors on a malformed envelope — check the container logs for the exact rejection |
| `make run` logs SQS `connection refused` / `AWS.SimpleQueueService.NonExistentQueue` | floci not started or not yet healthy, or `.env` points at the wrong port | `docker compose ps floci` should be `healthy`; `.env`'s `AWS_ENDPOINT_URL`/`SQS_QUEUE_URL` must use host port `4568`. `make docker-down && make docker-up` re-runs `init-floci.sh` |
| floci-ui shows "Not connected" or queues with empty attributes | `FLOCI_ENDPOINT` / `FLOCI_HOSTNAME` not set as in `docker-compose.yml` | Keep both compose env vars pointing at `floci` — see the comments on the `floci`/`floci-ui` services |
| Redelivering the same `id` re-runs the cascade | It shouldn't — this is exactly what `processed_events` prevents | Check the handler is still wrapped by `OffboardingConsumer.WithDedup` (platform-events `inbox.Handler`: `IsProcessed` before `Handle`, `MarkProcessed` only after it returns nil); a skipped duplicate counts in `platform_duplicate_messages_total`. See `TestHandle_DuplicateEvent_SkipsCascade` |

## Testing

| Layer | Location | Docker | Notes |
|---|---|---|---|
| Unit | beside production code | No | Fully isolated; mock all dependencies |
| RLS | `test/rls/` | Yes | Real Postgres via testcontainers; covers `FORCE ROW LEVEL SECURITY`, fail-closed, and no-GUC-leak-across-pooled-connection cases |
| Integration | `test/integration/` | Yes | Cross-layer (Postgres + Valkey via testcontainers) |
| E2E | `test/e2e/` | Yes | Full HTTP-stack request flows |

```bash
make race         # unit + integration + rls + e2e with -race, in parallel
make cover-func    # per-function coverage summary
```

### Canonical tests (do not break)

- **`test/rls/rls_test.go`'s `TestRLS_NoGUCLeakageAcrossPooledConnection`** — the critical case: two transactions back-to-back on one pooled connection, the second with no GUC bound at all, proving the `NULLIF(current_setting(...), '')` fail-closed cast actually holds under PgBouncer-style connection reuse, not just in theory.
- **`internal/adapter/inbound/consumer/offboarding_consumer_test.go`'s `TestHandle_CascadeFailure_DoesNotMarkProcessed_AllowsRetry`** — the check-then-mark-last ordering invariant: a crash or error mid-cascade must leave the event unmarked, so redelivery reruns the (idempotent) cascade to completion rather than silently skipping it forever.
- **`test/load/k6-group-mapping.js`** — k6 load test of GM-I1 (plus admin reads/writes) with SLO-1 thresholds; baseline in `test/load/README.md`: one pod (`PG_MAX_CONNS=20`) serves 200 GM-I1/s at p99 6 ms and saturates around 800/s (p99 158 ms, zero errors) — size replicas for ≤ ~400/s per pod.
- **`test/integration/hardening_test.go`** — concurrent first PUTs serialize on the advisory lock, the case-insensitive unique indexes, `23505` and the reconcile-lock `55P03` → `409 MAPPING_CONFLICT`, `lock_timeout` enforcement, and the cache invalidation fence.
- **`test/integration/audit_outbox_test.go`** — the audit outbox: one `pending_audit_entries` row per committed GM-2/GM-4/GM-5 PUT and none on rollback, RLS on the table, oversized metadata truncation, `TenantMembershipsPurged` redelivery adding no second entry, and the runner delivering from the `group_mapping_audit_drainer` role to `audittest.Server`; `audittest.RequireKnownTypes` checks every emitted type against Audit Log's taxonomy.
- **`test/rls/audit_outbox_rls_test.go`**, **`test/integration/audit_roles_test.go`**, **`test/integration/audit_fault_test.go`** — RLS on `pending_audit_entries` (cross-tenant insert denied, missing/empty GUC fails closed, no GUC leak across a pooled connection, the drainer reaches only the outbox, app and drainer roles unrelated); `VerifyRuntime` outbox drift and membership refusals (including the migration's), `VerifyDrainerRuntime`, the down migration keeping RLS on; and fault injection (an enqueue DB error rolls the write back, purge delete/lock errors, an `ApplySchema` error).
- **`internal/adapter/outbound/postgres/tenanttx_test.go`** — SQLSTATE classification, including `TestWrapConnErr_QueryCanceledPassesThrough` (a statement-timeout cancellation must never be reported as `db_unavailable`) and `TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText` (classification uses the structured `*pgconn.PgError.Code`, never the formatted error text).

### Coverage

`.github/scripts/coverage-gate.sh` reads `go tool cover -func=coverage.out`'s total and fails below `COVERAGE_THRESHOLD` (**98%**; `validate-test.yml` and `ci.yml` set `COVERAGE_THRESHOLD: '98'`). Coverage is measured over `./internal/...` (`COVER_PKG_LIST` in the Makefile, computed dynamically via `go list`), merged across the unit/integration/RLS suites via `scripts/merge_coverage.py`. The current merged total is **~99.8%**. Database error branches are covered by fault-injection integration tests (`test/integration/db_fault_test.go`), each in a throwaway database; what remains uncovered is an unreachable guard, two encode errors that cannot occur and the retry-exhausted deadlock branch.

## Environment variables

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `HTTP_PORT` | No | `8080` | Tenant-admin API (GM-1..GM-6), `/healthz`, `/readyz`, docs — never `/internal/*` |
| `INTERNAL_HTTP_PORT` | No | `8081` | GM-I1 only (`POST /internal/tenants/:id/group-resolution`), on its own listener so network policy can grant internal callers this port without the header-trusting tenant-admin API |
| `METRICS_PORT` | No | `9090` | `/metrics` port. `HTTP_PORT`, `INTERNAL_HTTP_PORT` and `METRICS_PORT` must all differ (startup fails otherwise) |
| `DATABASE_URL` | Yes | — | Runtime app-role DSN (`group_mapping_app`, `NOBYPASSRLS`); overrides the individual `PG_*` vars below. Parsed by `platform-pgcommon.ConfigFromEnv()`, not this service's own code |
| `PG_HOST` / `PG_PORT` / `PG_USER` / `PG_PASSWORD` / `PG_DBNAME` / `PG_SSLMODE` | No | `localhost` / `5432` / — / — / — / `require` | DSN parts used only when `DATABASE_URL` is unset |
| `PG_MAX_CONNS` / `PG_MIN_CONNS` | No | `10` / `0` (Helm: `20` / unset) | Pool sizing (LLD §3.3.2) — each GM-I1 call holds one connection for one transaction. `PG_MIN_CONNS` unset means 0 idle client connections, pgcommon's PgBouncer default: PgBouncer manages the server-side pool. Each must be a valid integer — a malformed value fails startup instead of silently falling back to pgcommon's default |
| `PG_SLOW_QUERY_THRESHOLD` | No | `200ms` | Queries slower than this are logged at WARN through the same Zap-backed logger as everything else |
| `PG_BOUNCER_MODE` | No | `true` (forced; the library's own default is `false`) | Transaction-local RLS GUC binding — `false` is **rejected** at startup (session-scoped binding would leak a tenant GUC across pooled connections); see `cmd/group-mapping/main.go` |
| `PG_STATEMENT_TIMEOUT` / `PG_LOCK_TIMEOUT` | No | `5s` / `3s` | Per-transaction `statement_timeout` / `lock_timeout` (`set_config(..., true)` at the start of every repository transaction) — honored with `DATABASE_URL` and behind PgBouncer. Go durations; malformed → startup fails, as does a `PG_LOCK_TIMEOUT` that is `0` or ≥ `PG_STATEMENT_TIMEOUT`. Reconcile-lock timeout expiry → `409 MAPPING_CONFLICT` |
| `MIGRATION_DATABASE_URL` | Yes when `MIGRATE_ONLY` or `RUN_MIGRATIONS` is true (no fallback to `DATABASE_URL`) | — | DSN for the schema migrations this service applies to itself (`internal/adapter/outbound/postgres`, via `platform-pgcommon/v2/pkg/migrate.Runner`). Must bypass PgBouncer (session-scoped advisory lock) and point at a role with DDL privileges — never the runtime `group_mapping_app` role. Used verbatim; `PG_STATEMENT_TIMEOUT` is never applied to migrations. Under Helm it is given only to the migration Job |
| `MIGRATE_ONLY` | No | `false` | Apply migrations and exit (the Helm migration Job's mode); `CATALOG_SERVICE_BASE_URL`/`SQS_QUEUE_URL` not required |
| `RUN_MIGRATIONS` | No | `true` | Migrate in-process at server startup; the chart sets `false` when its migration Job is enabled |
| `VALKEY_ADDR` | No | `localhost:6379` | Valkey/Redis address |
| `VALKEY_PASSWORD` | No | — | Valkey auth |
| `VALKEY_USERNAME` | No | — | Valkey ACL user (ElastiCache RBAC) |
| `VALKEY_TLS` | No | `false` | In-transit TLS to Valkey (ElastiCache transit encryption) |
| `CATALOG_SERVICE_BASE_URL` | Yes | — | Catalog Service base URL (GM-4 department validation) |
| `SQS_QUEUE_URL` | Yes | — | `tenant-lifecycle-groupmap-q` URL |
| `AWS_REGION` | No | `AWS_DEFAULT_REGION`, else `us-east-1` | AWS region for the SQS client |
| `AWS_ENDPOINT_URL` | No | — | SQS endpoint override, read by `config.go` — floci in local dev (`http://localhost:4568`) |
| `CATALOG_SQS_QUEUE_URL` | No | — | SQS URL for `catalog-groupmap-q`. When set, starts the `CatalogConsumer` which invalidates `gm:departments` on `DepartmentCatalogChanged` events (GM-OMA-12). When unset, `gm:departments` relies solely on its 600s TTL |
| `CATALOG_ROLES_SQS_QUEUE_URL` | No | — | SQS URL for `catalog-groupmap-roles-q`. When set, starts the `RolesConsumer` which invalidates `gm:roles` on `RoleCatalogChanged` events (ADR-0009). When unset, `gm:roles` relies solely on its TTL |
| `CATALOG_SQS_VISIBILITY_TIMEOUT` | No | `SQS_VISIBILITY_TIMEOUT` | VisibilityTimeout of `catalog-groupmap-q`. Defaults to `SQS_VISIBILITY_TIMEOUT` (60s) so both queues share the same default; set this only when the catalog queue is configured differently. Validated ≥1s/≤12h |
| `AUDIT_LOG_BASE_URL` | No | — (Helm: `http://iam-audit-log.iam.svc.cluster.local:8080`) | Audit Log base URL (`http(s)://host[:port]`, no path) the platform-audit outbox runner delivers AL-5 entries to. Empty disables delivery: entries still enqueue and wait in `pending_audit_entries` (`PlatformAuditDeliveryDisabled`). Read by platform-audit's `config.FromLookup`, not this service's own parser |
| `AUDIT_LOG_TIMEOUT` | No | `5s` | Bounds each AL-5 request; `1s`–`25s` (startup fails otherwise) |
| `AUDIT_SOURCE_SERVICE` | No | `iam-group-mapping` | AL-5 `source_service`. Must be `iam-group-mapping` — any other value fails startup (`config.group_mapping.purged` is producer-restricted to it) |
| `AUDIT_CALLER_DOMAIN` | No | `iam` | platform-audit caller domain (`iam` or `commercial`) |
| `AUDIT_MAX_METADATA_BYTES` | No | `8192` | Metadata size limit; must equal Audit Log's. An oversized GM-2/GM-4/GM-5 entry has `group_names` truncated to fit (`group_names_truncated: true`) |
| Other `AUDIT_*` | No | library defaults | Runner tuning (`AUDIT_DELIVERY_*`, `AUDIT_DISPOSED_RETENTION`, …) — platform-audit LLD §12 |
| `AUDIT_DRAINER_DATABASE_URL` | Yes in production (unless `MIGRATE_ONLY`) | — | DSN of `group_mapping_audit_drainer` (`NOBYPASSRLS`, migration `0002_audit_outbox`), the outbox runner's own pool (`audit_drainer`, 2 connections). Unset outside production: the runner is not started (WARN) and entries queue. Production also refuses the dev `group_mapping_audit_drainer_dev_password`. Helm: `envFromSecret` |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | No | — | Dummy static creds (`test`/`test`) for floci; production uses IRSA (see `deploy/iam/`) |
| `WRITE_CONCURRENCY` | No | `4` | Concurrent tenant-admin writes per pod (1..64). Excess writes wait without holding a DB connection, so writes can't starve GM-I1 of the pool |
| `VALKEY_ALLOW_NO_AUTH` | No | `false` | Production requires `VALKEY_PASSWORD` + `VALKEY_TLS=true`; set true only for a cache no other workload can reach |
| `CONSUMER_CONCURRENCY` | No | `4` | SQS consumer goroutine concurrency, 1..64 (non-integer or out of range fails startup) |
| `SQS_VISIBILITY_TIMEOUT` | No | `60s` | Must equal the queue's own VisibilityTimeout (1s..12h); the consumer extends visibility while a message is still processing |
| `SQS_QUEUE_DEPTH_INTERVAL` | No | `60s` | How often platform-events samples the queue's and DLQ's backlog into `platform_queue_depth` / `platform_dlq_depth` (`WithQueueDepthMetrics`); `0s` disables, otherwise ≥ `10s` (startup fails below). Needs `sqs:GetQueueAttributes` on the DLQ (`deploy/iam`) |
| `SQS_HANDLER_TIMEOUT` / `SQS_DRAIN_TIMEOUT` | No | `30s` / `35s` | Bound on one message's processing / how long shutdown waits for in-flight messages. Must be positive, and `SQS_DRAIN_TIMEOUT` ≥ `SQS_HANDLER_TIMEOUT` (startup fails otherwise) |
| `STALE_PURGE_OVERRIDE_EVENT_IDS` | No | — | Comma-separated `TenantMembershipsPurged` event UUIDs allowed through the 8-day stale-purge guard after an operator confirmed them (docs/runbooks.md); empty in normal operation, a malformed UUID fails startup |
| `APP_NAME` | No | `group-mapping` | `service` label on every metric, OTel `service.name`, log service name. Must stay `group-mapping`: gincommon derives the `iam_group_mapping_` Tier 3 prefix from it and refuses to start otherwise |
| `BUILD_VERSION` | No | the `-ldflags` stamp (`main.buildVersion`, `dev` if unset) | Build identity — the `version` label on `platform_build_info` only, and the OTel service version |
| `APP_ENV` | No | — | Read by platform-gincommon only, for its OTLP TLS and sampling defaults (`dev`/`local` → plaintext, always-sample) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | No | `localhost:4317` | OTLP/gRPC trace export target (bare `host:port`, no scheme); tracing is always initialized, against this default when unset. Metrics are scraped via Prometheus, not exported here |
| `OTEL_EXPORTER_OTLP_INSECURE` | No | `false` outside `APP_ENV=dev` | Set `true` for a plaintext (non-TLS) collector |
| `OTEL_TRACES_SAMPLER_RATIO` | No | `0.1` outside `APP_ENV=dev` | Trace sampling ratio in `[0,1]`; the Helm chart also sets `0.1` (GM-I1 is on every login path) |
| `OTEL_TRACES_IGNORE_REMOTE_PARENT_SAMPLED` | No | `false` | Read by platform-gincommon. `false` honours an incoming `traceparent`'s sampled flag; `true` re-samples such spans so an outside caller cannot force 100% sampling (the chart sets `false`: every caller is a platform service) |
| `LOG_LEVEL` | No | `debug` in dev, else `info` | Read by platform-gincommon's logger: `debug`/`info`/`warn`/`error` |
| `LOG_SAMPLING` | No | `false` | Read by platform-gincommon's logger; `true` enables Zap sampling, which could drop audit lines |
| `ENVIRONMENT` | No | `production` | One of `dev`/`development`/`local`/`test`/`staging`/`production` — anything else fails startup. Gates the docs surface (anything other than `production` always enables it) and selects the logger's dev-console vs. production-JSON format (`dev`/`development`/`local` → console at debug). Normalized (`dev`/`test`/`staging`/`prod`) into the `environment` label on every metric. `production` also enables the production startup guards (§ Security) |
| `DOCS_ENABLED` | No | `false` | Force-enable the docs surface in production |
| `DOCS_AUTH_TOKEN` | No (required in production when `DOCS_ENABLED=true`) | — | In production, the docs surface requires `Authorization: Bearer <token>` (constant-time compare) |

Booleans (`MIGRATE_ONLY`, `RUN_MIGRATIONS`, `VALKEY_TLS`, `DOCS_ENABLED`, `PG_BOUNCER_MODE`) are parsed with `strconv.ParseBool` — an unrecognized value fails startup rather than silently meaning `false`. All config errors are reported together (`errors.Join`).

See [`.env.example`](.env.example) for the full, current list with local-dev defaults.

## Security

- **Row-Level Security** on all three mapping tables, `FORCE`d, fail-closed on a missing tenant GUC — see [ARCHITECTURE.md § Row-Level Security](ARCHITECTURE.md#row-level-security-rls-and-guc-injection).
- **`group_mapping_app`** (the runtime role) is `NOBYPASSRLS` and only ever granted `SELECT, INSERT, UPDATE, DELETE` — never `BYPASSRLS`, never DDL. Migration `0001_init` creates it `NOLOGIN` with no password (the login password is provisioned out of band; for docker-compose, `deploy/local/postgres-init/01-app-role.sql`), refuses to proceed if an existing role is `SUPERUSER` or `BYPASSRLS`, and revokes `CREATE` on schema `public` from `PUBLIC`.
- **`member` cannot be assigned via a group mapping** — enforced at the domain layer before any DB call, so it can't be bypassed by a repository bug.
- **GM-I1 is mTLS-only, on its own port** — no RBAC check in-process; the network boundary (service mesh / mTLS) is the control. It listens only on `INTERNAL_HTTP_PORT`, because the tenant-admin API trusts gateway identity headers: on a shared port, any caller allowed to reach GM-I1 could also reach `/api/v1` and forge `x-tenant-roles`.
- **`group_mapping_audit_drainer`** (platform-audit's outbox runner role, migration `0002_audit_outbox`) is also `NOBYPASSRLS`: `SELECT, INSERT, UPDATE, DELETE` on `pending_audit_entries` only (no grant on any mapping table), cross-tenant through its own `audit_drainer_all` policy. Created `NOLOGIN`; the migration refuses a drainer that is, or is a member of, a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction; at startup `postgres.VerifyDrainerRuntime` refuses an unsafe drainer role (`ErrUnsafeDrainerRole`), and `VerifyRuntime` refuses an app role that is a member of the drainer role; its login password is provisioned out of band like `group_mapping_app`'s (docker-compose: `deploy/local/postgres-init/02-audit-drainer-role.sql`). `group_mapping_app` gets only `SELECT, INSERT` on `pending_audit_entries`, and startup fails if it cannot `INSERT` (`auditoutbox.CheckEnqueueAccess`).
- **Startup guards:** always refuses an unknown `ENVIRONMENT`, an invalid boolean, `PG_BOUNCER_MODE=false`, and an `AUDIT_SOURCE_SERVICE` other than `iam-group-mapping`; in production also refuses `DOCS_ENABLED=true` without `DOCS_AUTH_TOKEN`, a Valkey without `VALKEY_PASSWORD` + `VALKEY_TLS=true` (unless `VALKEY_ALLOW_NO_AUTH=true`), a `DATABASE_URL`/`PG_PASSWORD` still carrying the dev `group_mapping_app_dev_password`, and a missing `AUDIT_DRAINER_DATABASE_URL` or one carrying the dev `group_mapping_audit_drainer_dev_password`.
- **Gateway / network (Helm):** the HTTPRoute requires `ingress.gateway.jwt.providers` (`claimToHeaders` for `x-user-id`/`x-tenant-id`/`x-tenant-roles`; Envoy strips client-supplied copies) unless `allowUnauthenticated`; NetworkPolicy admits GM-I1 callers only from the `networkPolicy.internalCallers` allowlist, and only to `service.internalPort` (render fails when empty unless `allowNoInternalCallers=true`); ingress/HTTPRoute paths must start with `/api/`; Istio `AuthorizationPolicy`/`PeerAuthentication` (`mesh.*`) — required under `strictProduction` unless `mesh.acknowledgeNoMesh=true`; app credentials only via `existingSecret` under `strictProduction`.
- **Docs surface** carries CSP, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff` on every response, and is off by default in production.
- **Dependency scanning**: `govulncheck` (`make vuln-check`), Trivy CVE scan in CI, a nightly re-scan (`scheduled-security.yml`: govulncheck + Trivy of the released and `main` images). Dependabot is currently disabled platform-wide; its config is kept as `.github/dependabot.yml.disabled`.

## Observability

### Metrics

Metrics follow the Enterprise Platform Observability Standard. [`docs/observability/README.md`](docs/observability/README.md) explains how it is applied (tiers, identity labels, library metrics, CI enforcement, governance, SLOs, HPA); the contract is [`deploy/monitoring/metrics-inventory.yaml`](deploy/monitoring/metrics-inventory.yaml), and `make metrics-check` gates it. The per-metric reference, [`docs/observability/metric-registry.md`](docs/observability/metric-registry.md), is generated from the inventory by `make metrics-inventory` and never hand-edited.

**Identity labels.** Every series carries `domain="iam"`, `service` (`APP_NAME`, else `group-mapping`) and `environment` (`ENVIRONMENT` normalized to `dev`/`test`/`staging`/`prod`), injected once in `cmd/group-mapping/telemetry.go` (`gincommon.Config`, and the same identity passed to `events.InitMetrics`/`pgmetrics.InitWithIdentity`/`audit.InitMetrics`), never at a call site. `version` is only on `platform_build_info`, by design — join on it to break a query down by build. The Go runtime families (`go_*`, `process_*`, `promhttp_*`) carry none and are exempt. `cmd/group-mapping/metrics_contract_test.go` and `.github/scripts/check-metrics-standard.py` enforce this.

- **Tier 1 (`platform_*`):** none emitted by the service itself; every `platform_*` family on `/metrics` comes from a shared library (below). platform-events records `platform_messages_received_total{queue}`, `platform_messages_processed_total{queue,event_type}`, `platform_messages_failed_total{queue,event_type,reason}`, `platform_retry_total{operation,event_type}` and `platform_dlq_messages_total{operation,event_type,reason}` (`reason` `malformed`, `decode_error`, `max_receive_count`, `explicit` — this service's own forwards — or `max_attempts`) around the offboarding consumer.
- **Tier 2 (`iam_*`):** none adopted.
- **Tier 3 (`iam_group_mapping_`-prefixed, `internal/observability/metrics.go`), twelve metrics:** `writes_total{mapping_type,result}`, `resolution_calls_total{result}`, `tenant_offboarding_cascade_total{result}`, `unknown_event_acknowledged_total{consumer,event_type}`, `dead_lettered_messages_total{queue,event_type,reason}` (the 5th and last delivery, `reason="retries_exhausted"`, and each permanent reject forwarded to the DLQ under its own reason: `schema_violation`, `malformed_envelope`, `payload_mismatch`, `stale_purge`), `cache_requests_total{key,result}`, `cache_invalidation_failures_total` (a post-commit invalidation that failed after its retry), and `request_timeouts_total{route}` (requests the handlers answered `503 REQUEST_TIMEOUT`, pre-initialized per route; gincommon's `platform_http_request_timeouts_total` counts only timeouts no handler answered, so `GroupMappingRequestTimeouts` fires on either), `catalog_invalidations_total{result}` (`gm:departments` invalidations triggered by `DepartmentCatalogChanged`) and the histogram `catalog_request_seconds{outcome}` (Catalog Service fetch latency). Plus the gauges `cache_hit_ratio{key}` (`gm:departments`/`gm:mappings`; not pre-initialized, so idle pods report no ratio) and `db_up` (the `/readyz` Postgres check, 1/0). `writes_total`/`resolution_calls_total` count a client-canceled request as `result="canceled"`, not `error`.
- **Library-owned metrics:** `platform_http_*`, `platform_build_info`, and `platform_unclassified_errors_total{transport}` (`platform-gincommon/v2`); `platform_messages_*`, `platform_retry_total`, `platform_dlq_messages_total`, `platform_duplicate_messages_total{queue,event_type}` (from its inbox dedup), `platform_message_processing_duration_seconds`, `platform_dependency_request_seconds`, `platform_queue_depth` / `platform_dlq_depth` (`{queue}`, the source queue's name; sampled every `SQS_QUEUE_DEPTH_INTERVAL` by `WithQueueDepthMetrics`, registry-proposed so graphed only) and `platform_library_info` (`platform-events`); `platform_db_*`, labelled `pool` (`platform-pgcommon`; the outbox runner's pool is `pool="audit_drainer"`); the 17 `platform_audit_*` families (`platform-audit`, registered by `audit.InitMetrics` in `initMetrics` with the same identity — outbox backlog gauges, deliveries, invalid entries, runner heartbeat; all governance-approved, `canonical`), alerted on by the library's vendored rules (`templates/prometheusrule-platform-audit.yaml`). `platform_outbox_*` is registered but never incremented, since this service publishes zero events.
- **No legacy names:** the pre-standard `group_mapping_*` names, `group_mapping:*` recording rules and `group_mapping_requests_per_second` adapter rule were removed with no compatibility period, since nothing had been deployed. [`docs/observability/migration.md`](docs/observability/migration.md) maps every pre-standard name to its replacement.

Every alert's `runbook_url` points at [`docs/observability/runbooks.md`](docs/observability/runbooks.md)`#<anchor>`. [`docs/runbooks.md`](docs/runbooks.md) keeps only operational procedures: deploy and rollback, startup refused, a stale `TenantMembershipsPurged` refused, accepted risks, backup and restore.

### Tracing and logs

`gincommon.InitTracingWithConfig` (`cmd/group-mapping/telemetry.go`), always initialized with the same `{service, version, domain, environment}` identity as the metrics, exporting to `OTEL_EXPORTER_OTLP_ENDPOINT` (default `localhost:4317`), plus a `db.query` span per query via `pgcommon.Config.Tracer` (`observability.NewPgTracer`). Logs, metrics and traces all go through platform-gincommon: no production code imports OpenTelemetry, Prometheus, `log/slog`, Zap or `log`. `internal/observability` forwards to platform-gincommon's logging, tracing and metrics APIs, and golangci `depguard` (`observability-through-gincommon`) enforces it. Structured Zap logs never carry a credential or GUC value — only identifiers (`trace_id`, `request_id`, `tenant_id`, `user_id`).

## Deployment

### Container image — one binary

Unlike a sibling service that ships a separate CronJob-dispatched binary, this repo produces exactly one image: `cmd/group-mapping` is both the `ENTRYPOINT` and the process running the HTTP server, the in-process SQS consumer, the platform-audit outbox runner, and the hourly `processed_events` cleanup goroutine — there is no second binary.

Two-stage `Dockerfile`: `golang:1.26.10-bookworm` builder (base image pinned to a SHA digest), runtime is `gcr.io/distroless/static-debian13:nonroot` (no shell, non-root) — only the compiled binary is copied in. `EXPOSE 8080 8081 9090`.

### Helm chart

`deploy/helm/group-mapping/` renders one `Deployment` and, deliberately, **no `CronJob`** — see [Background jobs you may observe](#6-background-jobs-you-may-observe) above. HPA: `minReplicas: 2` / `maxReplicas: 10`, CPU 70% (memory scaling opt-in, off by default; plus an optional RPS-based scaling metric, `iam_group_mapping_requests_per_second` via `deploy/monitoring/prometheus-adapter-rule.yaml`, off by default). PDB `maxUnavailable: 1`. Preferred per-hostname anti-affinity plus zone/hostname topology spread (`ScheduleAnyway`). `image.digest` pins the image by digest. Resources: CPU `250m`/`1`, Memory `256Mi`/`512Mi`. `terminationGracePeriodSeconds: 90` (a 5s `preStop` sleep plus the shutdown sequence in `main.go`: HTTP + internal servers concurrently, 20s — longer than the 15s request timeout — then metrics, SQS consumer with the audit outbox runner's `Stop` in parallel (≤10s, `auditStopTimeout`, so it adds nothing to the worst case), catalog consumer (12s), audit drainer pool (2s), DB pool (10s) — 84s worst case, 6s under the grace period). `startupProbe` budget is 60s before liveness/readiness take over.

### Migration safety

Migrations (`internal/adapter/outbound/postgres/migrations/0001_init` and `0002_audit_outbox`, preceded by the platform-events inbox and platform-audit outbox library schemas) run as a Helm **pre-install/pre-upgrade hook Job** (`templates/migration-job.yaml`, same image with `MIGRATE_ONLY=true`, its own ServiceAccount/Secret/NetworkPolicy; `values.migration.*`), so a failed migration fails the release before any pod rolls and the DDL-role DSN never lives in app pods (`RUN_MIGRATIONS=false` there). Supply it via `migration.existingSecret` (production) or `migration.databaseURL`. The service has never been deployed, so its own schema changes are still folded into `0001_init`; `0002_audit_outbox` is separate because it configures a library-owned table (RLS, grants, the drainer role) that must exist first. Once a real environment exists, migrations become additive only.

## CI

- **`validate-quality.yml`** — fmt/tidy/vet/lint/vuln/mod-verify, plus `make audit-typecheck` (platform-audit's `audittypecheck`: emitted audit entry types vs Audit Log's taxonomy; warnings only — `audittest.RequireKnownTypes` in the integration suite is the blocking check).
- **`validate-chart.yml`** (job `Validate / Chart`, gates the image push) — Helm lint/render, kubeconform, promtool, monitoring drift, runbook-anchor and `fail()`-guard checks, plus the metrics standard (`check-metrics-standard.py`) and the `docs/observability/metric-registry.md` staleness check (`render-metric-registry.py --check`) (`.github/scripts/validate-chart.sh`, runnable locally; `make metrics-check` runs the two metrics checks alone). Every alert's `runbook_url` must resolve to a heading in [`docs/observability/runbooks.md`](docs/observability/runbooks.md). A docs-only change still runs the full pipeline when it touches `docs/observability/runbooks.md` or `docs/observability/metric-registry.md`.
- **`validate-test.yml`** — race detector (unit · integration · rls) + coverage gate (**≥ 98%**, `.github/scripts/coverage-gate.sh`) + architecture lint (`go-arch-lint`) + Swagger staleness check (`make swag-check`) + end-to-end tests.
- **`ci.yml`** — orchestrates the above on every push/PR, then on `main` pushes the image by digest, Trivy-scans that digest, and tags exactly the scanned digest.
- **`release.yml`** — on a `v*` tag: validate → build binary (5 platforms) → Docker image (pushed by digest, Trivy-scanned, then tagged + CycloneDX SBOM + Cosign keyless signing + SLSA provenance; all actions SHA-pinned) → deploy-gate (digest-pinned Helm deploy with the migration Job; app and migration credentials only from pre-provisioned Secrets named by `vars.APP_EXISTING_SECRET`/`vars.MIGRATION_EXISTING_SECRET` or the overlay — no credential passes through the workflow; Prometheus 5xx check on non-probe `platform_http_requests_total` + auto-rollback, which fails on an unset `PROMETHEUS_URL` unless explicitly skipped via `skip_health_gate`/`ALLOW_SKIP_HEALTH_GATE`, and passes with a warning when there was no non-probe traffic) → promote (applies `X.Y.Z`/`X.Y`/`X`/`latest` only after deploy-gate; never overwrites an existing version tag) → GitHub Release publish. Validate jobs run with `secrets: inherit`.
- **`scheduled-security.yml`** — nightly govulncheck + Trivy re-scan of the released (`latest`) and `main` images. See [VERSIONING.md](VERSIONING.md) for the full tagging procedure.
- **`changelog-check.yml`** — requires a `[Unreleased]` entry in `CHANGELOG.md` for any PR touching `cmd/`, `internal/`, `api/`, or `deploy/`.

**Required GitHub Actions repository secret: `GO_PRIVATE_TOKEN`** — every workflow that runs `go mod download` needs it to fetch the private `platform-events`/`platform-gincommon`/`platform-pgcommon`/`platform-audit` modules.

## Docker

```bash
make docker-up     # start Postgres + Valkey + floci + floci-ui
make build           # compile bin/group-mapping
make run             # run against the local stack, sourcing .env (migrations run in-process at startup)
```

### What the bundled `docker-compose.yml` starts

`make docker-up` only starts `postgres`/`valkey`/`floci`/`floci-ui`, not `group-mapping` itself — local dev typically still runs the service via `make run` for fast rebuilds:

| Container | Image | Host port(s) | Purpose |
|---|---|---|---|
| `postgres` | `postgres:19-alpine` | `5535 → 5432` | Primary store (offset from sibling services' ports so stacks can coexist) |
| `valkey` | `valkey/valkey:9.2.1-alpine` | `6379` | Advisory cache |
| `floci` | `floci/floci:2.6.0-compat` | `4568 → 4566` | AWS emulator — only SQS is provisioned (`init-floci.sh`); no SNS/Glue, since this service publishes zero events |
| `floci-ui` | `floci/floci-ui:0.10.0` | `4501 → 4500` | Web console for `floci` — http://localhost:4501 |
| `group-mapping` | built from local `Dockerfile` | `8080` (HTTP), `8081` (internal, GM-I1), `9090` (metrics) | The service itself, only via `make compose-up`, not `make docker-up` |

To run the whole stack containerized, including the service itself:

```bash
make compose-up     # start everything, including the service itself
make compose-down    # stop and remove containers + volumes
```

Note that `group-mapping`'s compose environment points `CATALOG_SERVICE_BASE_URL` at `http://catalog-service:8080`, a container this compose file does not itself start — GM-4 writes will fail closed (`503 CATALOG_SERVICE_UNAVAILABLE`) under `compose-up` unless you run or stub a Catalog Service reachable at that name, or override the env var.

### Building the service image

```bash
docker build -t group-mapping:local --secret id=go_private_token,src=<(echo "$GO_PRIVATE_TOKEN") .
```

### Health and readiness

| Endpoint | Returns | Checks |
|---|---|---|
| `GET /healthz` | `200 {"status":"ok"}` / `503 {"status":"unhealthy","audit_runner":"stalled"}` | Liveness — never inspects an external dependency. `503` only when platform-audit's outbox runner loop has stalled (`Runner.Alive`), so the kubelet restarts the pod; an Audit Log or database outage does not stall it. The runner is never part of `/readyz` |
| `GET /readyz` | `200`/`503` | `503` only if Postgres fails. A saturated pool whose server answered a query within the last 10s counts as ready without pinging; anything else is pinged (and fails if the database is hung). Valkey and the Catalog Service are reported `"degraded"` (status `"degraded"`, still `200`), cached 30s; the Catalog check answers without I/O if a fetch succeeded in the last 10 minutes and none failed since, and treats any non-200 (incl. 401/403) as unhealthy. Checks run concurrently within 2s |

### Minimum required environment variables

```bash
# PostgreSQL
DATABASE_URL=postgres://group_mapping_app:...@localhost:5535/group_mapping?sslmode=disable
MIGRATION_DATABASE_URL=postgres://group_mapping:...@localhost:5535/group_mapping?sslmode=disable

# Outbound / inbound
CATALOG_SERVICE_BASE_URL=http://localhost:8084
SQS_QUEUE_URL=http://localhost:4568/000000000000/tenant-lifecycle-groupmap-q
```

## Cross-service dependencies

Reads (GM-1/GM-3/GM-6, and the tenant-offboarding consumer) have **no** synchronous cross-service dependency — Postgres + Valkey only.

| Operation | Sync dependency | Posture | On failure |
|---|---|---|---|
| GM-2/GM-5 (dept-role / tenant-role reconcile) | none | n/a | Ordinary DB-only failure mode |
| GM-4 (dept reconcile) | Catalog Service | **fail-closed** on a cold cache; cache + last-known-good on a warm one | `503 CATALOG_SERVICE_UNAVAILABLE` only when both the cache is cold and the Catalog Service is unreachable |
| GM-2/GM-4/GM-5 and the purge cascade (audit) | none — Audit Log Service (AL-5) is called asynchronously by platform-audit's outbox runner | transactional outbox: the entry is enqueued into `pending_audit_entries` in the write's own transaction, delivered later with retries | An Audit Log outage only grows the `pending_audit_entries` backlog (`platform_audit_pending_entries`, `PlatformAudit*` alerts); it never delays, fails or rolls back a mapping write |
| GM-I1 (JIT resolution) | — (this service is the callee) | — | This service down blocks only *new* JIT grants for federated logins; Org & Membership's own cache/fallback tier means a login itself always completes |
| Tenant-offboarding cascade (consumer) | none | async, idempotent | A stalled consumer strands inert rows for an already-offboarded tenant — never a live authorization gap |
| DepartmentCatalogChanged consumer (optional) | none (invalidates local cache) | async, idempotent, optional | When `CATALOG_SQS_QUEUE_URL` is unset, `gm:departments` TTL self-heals in ≤600s |

## Out of scope

| Concern | Where it lives |
|---|---|
| Group membership itself — who is *in* a group | A different service; this one only maps *group names* to *department/role* |
| Authorization decisions | The caller of GM-I1 — this service only answers "what does this group map to," never "is this user allowed to do X" |
| Department/plan catalog data | Catalog Service — this service only validates department ids against it |
| Publishing events | Deliberately zero. If a future requirement needs this service to publish, that's a new architectural component (event outbox, SNS producer, Glue schema registration), not an extension of the existing SQS-only consumer. The platform-audit `pending_audit_entries` outbox is audit-only: it delivers AL-5 entries to Audit Log over HTTP and publishes nothing to the event bus |

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for development setup, extending the service, testing requirements, and the PR checklist.

| Document | Description |
|---|---|
| [`.claude/CLAUDE.md`](.claude/CLAUDE.md) | Top-level guidance for Claude Code working in this repo |
| [`.claude/database.md`](.claude/database.md) | Tables, RLS, pool config, migrations, triggers |
| [`.claude/api-and-events.md`](.claude/api-and-events.md) | Endpoints, cache keys, the one consumed event, AsyncAPI contract |
| [`.claude/flows-and-concurrency.md`](.claude/flows-and-concurrency.md) | Reconcile algorithm, write flows, department validation, JIT resolution, offboarding cascade |
| [`.claude/operations.md`](.claude/operations.md) | Security, observability, configuration, CI/CD |
| [`.claude/development-guide.md`](.claude/development-guide.md) | Design decisions, extending, workflow, troubleshooting, error codes |
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | Detailed architecture narrative with diagrams |
| [`docs/lld/iam-lld-group-mapping-jit-config-service.md`](docs/lld/iam-lld-group-mapping-jit-config-service.md) | Full LLD — §16 open-question register, §17 error taxonomy, §19 migration strategy |
| [`docs/observability/README.md`](docs/observability/README.md) | How the Enterprise Platform Observability Standard is applied: tiers, identity labels, library metrics, CI enforcement, governance, SLOs, HPA |
| [`docs/observability/metric-registry.md`](docs/observability/metric-registry.md) | Every metric, label, recording rule and alert — generated by `make metrics-inventory` from the inventory, registry mirror and rules, never hand-edited |
| [`docs/observability/migration.md`](docs/observability/migration.md) | Removed pre-standard metric names → their replacements (no compatibility period) |
| [`docs/observability/runbooks.md`](docs/observability/runbooks.md) | One runbook per alert (the target of every `runbook_url`) |
| [`docs/runbooks.md`](docs/runbooks.md) | Operational procedures: deploy/rollback, startup refused, stale purge refused, accepted risks, backup/restore |
| [`deploy/monitoring/metrics-inventory.yaml`](deploy/monitoring/metrics-inventory.yaml) | The metrics contract CI checks against the registry mirror (`metrics-registry.yaml`) |
| [`VERSIONING.md`](VERSIONING.md) | SemVer scope, release process, compatibility matrix |
| [`docs/architecture/`](docs/architecture/README.md) | Mermaid diagram sources |

## License / ownership

Internal BCBP Solutions IAM microservice. Owned by `@BCBP-SOLUTIONS-FZC-LLC/iam-team` — see [`.github/CODEOWNERS`](.github/CODEOWNERS) for area-specific ownership (event contract, migrations, `deploy/`).
