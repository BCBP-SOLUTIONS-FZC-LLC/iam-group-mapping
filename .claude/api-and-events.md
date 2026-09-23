# API Contract

**All routes under `/api/v1`** for tenant-admin endpoints; one internal route lives at `/internal/...`.

**Three route classes:**
- **Public (tenant-admin) routes** (`/api/v1/tenants/:id/group-mappings/...`) — reached through the gateway with JWT already validated upstream. This service trusts `X-Tenant-Id`/`X-User-Id`/`X-Roles` headers, parsed by `gincommon.ProtectedMiddlewares` into a `RequestContext`.
- **Internal route** (`/internal/tenants/:id/group-resolution`, GM-I1) — mTLS-only network path. No `ProtectedMiddlewares`, no RBAC check in-process at all; tenant isolation is enforced by RLS alone. The network boundary *is* the control.
- **Infra routes** (`/healthz`, `/readyz`, `/metrics`, docs surface) — unauthenticated (docs surface has its own optional bearer gate, see below).

**Authorization per route:**
- **Public:** every GM-1..GM-6 route requires `requireRoles("tenant_admin", "owner")` — anything else is `403 forbidden`.
- **`requireOwnTenant()` (GM-D9 security fix):** rejects `403 forbidden` unless the gateway-verified `rc.TenantID` equals the `:id` path parameter. Without this, a `tenant_admin` of tenant A could read/overwrite tenant B's mappings simply by naming tenant B's UUID in the URL — RLS alone doesn't stop this because RLS trusts whatever tenant id the *application* binds to the GUC. This check runs before that binding happens.
- **Internal (GM-I1):** no RBAC in-process; mTLS-only network path.

**Full-replacement PUT semantics:** every `PUT` on GM-2/GM-4/GM-5 is a full-replacement reconcile — the request body is the complete desired state for that tenant and mapping type; the service computes the minimal insert/delete/update diff against what's currently stored. Omitting a row deletes it. Re-submitting the same body twice is a no-op the second time (no writes, not even an `updated_at` bump on unchanged rows).

**Endpoint table (8 total, plus infra/docs):**

| # | Method | Path | Purpose |
|---|--------|------|---------|
| GM-1 | `GET` | `/api/v1/tenants/:id/group-mappings/department-roles` | List every `group → role_code` mapping (cache-aside read) |
| GM-2 | `PUT` | `/api/v1/tenants/:id/group-mappings/department-roles` | Full-replacement reconcile. `role_code` ∈ `preparator`, `reviewer`, `approver` |
| GM-3 | `GET` | `/api/v1/tenants/:id/group-mappings/departments` | List every `group → department_id` mapping (a group may map to more than one department) |
| GM-4 | `PUT` | `/api/v1/tenants/:id/group-mappings/departments` | Full-replacement reconcile. Every `department_id` validated against the Catalog Service before the write; batch fails closed on any invalid id |
| GM-5 | `PUT` | `/api/v1/tenants/:id/group-mappings/tenant-roles` | Full-replacement reconcile. `role_code` ∈ `tenant_owner`, `tenant_admin`, `tender_admin` — **`member` always rejected** (`invalid_role`, 400) |
| GM-6 | `GET` | `/api/v1/tenants/:id/group-mappings/tenant-roles` | List every `group → tenant_role` mapping |
| GM-I1 | `POST` | `/internal/tenants/:id/group-resolution` | JIT resolution. Body `{"groups": [...]}`. Returns the subset of the tenant's configured mappings across all three tables whose `keycloak_group_name` matches (case-insensitively) a supplied name. **Always a live read** — see `flows-and-concurrency.md` |
| — | `GET` | `/healthz` | Liveness — never inspects dependencies, always `200 {"status":"ok"}` |
| — | `GET` | `/readyz` | Readiness — pings Postgres, Valkey, and the Catalog Service (3s timeout each); `503` if **any** fails |
| — | `GET` | `/metrics` | Prometheus exposition, on a **separate** port (`METRICS_PORT`, default `9090`) |
| — | `GET` | `/`, `/docs` | Docs landing page |
| — | `GET` | `/swagger/*any` | Interactive Swagger UI (BCBP dark theme), generated via `make swag` |
| — | `GET` | `/asyncapi` | Browsable AsyncAPI catalog, split into Published/Consumed sections (only Consumed has content) |
| — | `GET` | `/asyncapi.yaml` | Raw AsyncAPI 3.0 spec |

**Request/response DTO shapes (`internal/adapter/inbound/http/dto.go`):**
- GM-1/GM-2: `{"mappings":[{"keycloak_group_name","role_code"}]}` (both `binding:"required"`); response item adds `id, tenant_id, record_version, created_at, updated_at`.
- GM-3/GM-4: `{"mappings":[{"keycloak_group_name","department_id"}]}` — `department_id` is a **string**, parsed via `uuid.Parse` in `fromDeptMappingInput` (a malformed UUID is a `400 invalid_request`, never silently zeroed).
- GM-5/GM-6: same shape as GM-1/2 for tenant roles.
- GM-I1: request `{"groups": [...]}` (bare array, not `required`); response `{"dept_mappings":[...], "dept_role_mappings":[...], "tenant_role_mappings":[...]}` — the one response that is **not** the generic `{"mappings":[...]}` envelope, since it spans all three tables. All three arrays are always emitted as `[]`, never `null` (`domain.NewGroupResolution()` guarantees this).

**Request hardening:** `maxBodySize()` caps POST/PUT/PATCH bodies at 1 MiB. `requireJSONContentType()` rejects a non-`application/json` body on GM-2/GM-4/GM-5/GM-I1 with **415**. `engine.HandleMethodNotAllowed = true` returns **405** (not 404) for a wrong verb on a known path. `gincommon.TimeoutMiddleware(15s)` covers the whole request including DB/cache/catalog round-trips.

**Error envelope shape:** wire type is `gincommon.ErrorResponse`:

```json
{
  "error":      "department_not_in_catalog",
  "status":     422,
  "trace_id":   "…",
  "request_id": "…"
}
```

Domain error codes and their HTTP mapping (`internal/core/domain/errors.go` → `internal/adapter/inbound/http/errors.go`'s `respondDomainError`):

| Code | Status | Meaning |
|------|--------|---------|
| `invalid_role` | 400 | `role_code = "member"` on a tenant-role mapping — membership is owned elsewhere; mapping a group to it is meaningless |
| `invalid_request` | 400 | Generic validation/bind/path-param failure |
| `department_not_in_catalog` | 422 | A `department_id` doesn't exist or isn't active in the Catalog Service |
| `catalog_service_unavailable` | 503 | Catalog Service unreachable **and** the local cache is cold — write fails closed |
| `db_unavailable` | 503 | A Postgres connectivity/resource SQLSTATE (class 08/53/57/58, excluding `query_canceled`) or a closed pool, classified by `wrapConnErr` (`tenanttx.go`) |
| `internal_server_error` | 500 | Any error with no recognized domain code |

Plus HTTP-layer statuses not modeled as `domain.Error`: `unauthorized` (401, missing/invalid `RequestContext`), `forbidden` (403, role or `requireOwnTenant` mismatch), `unsupported_media_type` (415), `405` (wrong verb). The docs-auth bearer-token failure uses a bespoke, non-`gincommon` shape: `{"code":"unauthorized","message":"docs require Authorization: Bearer <DOCS_AUTH_TOKEN>"}`.

**No optimistic locking / concurrency headers on writes.** `record_version` is returned in every response but is a pure audit column bumped by the `touch_row()` DB trigger — no endpoint accepts an `expected_version` or does a `WHERE record_version = $n` compare. Concurrent PUTs to the same tenant+table serialize via a `SELECT ... FOR UPDATE` lock inside the transaction, not via version headers. See `flows-and-concurrency.md`.

# Caching

**Cache:** Valkey via `go-redis/v9` (`internal/adapter/outbound/valkey/`).

| Key | Value | TTL | Populated by | Invalidated by |
|-----|-------|-----|---------------|-----------------|
| `gm:departments` | Catalog Service department list (`[{id,code,name,is_active}]`) | 600 s | `catalogclient.Client.departments()` on a miss | **Never explicitly** — relies purely on TTL expiry; there is no delete/invalidate call for this key anywhere in the codebase |
| `gm:mappings:{tenant}:local` | `{dept_mappings, dept_role_mappings, tenant_role_mappings}` snapshot for the tenant | 120 s | `GroupMappingService.mappingsSnapshot` on a miss (`loadFullSnapshot` → `SetMappings`) | `invalidateMappingsCache` after every successful GM-2/GM-4/GM-5 write, and after the `TenantMembershipsPurged` cascade — best-effort (`DEL` failure is logged, not fatal; short TTL self-heals) |

**GM-1/GM-3/GM-6 read this cache. GM-I1 deliberately never does.** `ResolveGroups` (GM-I1) calls `loadFullSnapshot` directly — the same function GM-1/3/6 use on a cache *miss* — but never touches `cache.GetMappings`/`SetMappings`. This is documented explicitly in `internal/core/port/cache.go`'s port comment (LLD §6.2, invariant GM-D3): the JIT resolution path must always reflect the current DB state, since it drives login-time authorization decisions elsewhere.

**Cache-aside read (GM-1/3/6):**
```
GET gm:mappings:{tenant}:local
  hit  → return cached snapshot
  miss → loadFullSnapshot (concurrent GetMappings across all 3 repos, via errgroup)
       → SetMappings (back-fill, 120s TTL)
       → return
```

**Invalidation:** best-effort `DEL` after the write's transaction has already committed (never before — pre-commit invalidation would race with a concurrent read and re-populate stale data). Cache unavailability degrades latency, not correctness — every write is safe to serve from Postgres directly.

# Events

## Publishing — none

**This service publishes zero events.** There is no outbox table, no SNS/EventBridge producer, no event-publisher port anywhere in this codebase. `api/asyncapi.yaml`'s top-level description states this explicitly, and it is restated in `main.go`'s and `offboarding_consumer.go`'s package docs. The AsyncAPI spec's `published` tag exists purely for structural symmetry with sibling IAM services and carries zero messages today. **Do not add a publisher without updating the AsyncAPI spec's `published` tag and this doc.**

## Consuming — one event: `TenantMembershipsPurged`

- **Queue:** `tenant-lifecycle-groupmap-q` (SQS), configured via `SQS_QUEUE_URL`. **DLQ:** `tenant-lifecycle-groupmap-q-dlq`, `maxReceiveCount=5`, 8-day retention (691200 s).
- **Wiring** (`cmd/group-mapping/main.go`): `events.NewSQSConsumer(events.SQSConfig{QueueURL, Region, MaxMessages:10, WaitSeconds:20}, offboardingConsumer.Handle, consumeradapter.Options(CONSUMER_CONCURRENCY default 4, logger)...)` — `Options` (`internal/adapter/inbound/consumer/options.go`) = `WithConcurrency`, `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(DeadLetterHandler(logger))`, `WithConsumerCodec(GlueDecoder{})`. **`GlueDecoder`** strips the Glue header iam-org-membership adds when its registry is configured — platform-events decodes `data` *before* `Handle` whenever `dataschema` is set, so without it every such message failed decode into the DLQ; it needs no Glue client or permission. The dead-letter handler is **observability-only** — it always returns a non-nil error, so it never itself deletes a message; the actual DLQ move is entirely SQS's own redrive policy. It fires on the **5th and last** delivery: platform-events calls it only when the receive count *exceeds* `WithMaxReceiveCount`, and SQS never makes a 6th delivery, so the old value `5` meant it never fired at all (proven by `test/integration/consumer_floci_test.go`). `WithVisibilityTimeout` is deliberately never set — SQS's own configured value is authoritative. `events.InitWithRegisterer(serviceName, buildVersion, gincommon.MetricsRegisterer())` is called alongside `pgmetrics.InitWithRegisterer(...)` (same registerer) to register `platform-events`' own consume-side Prometheus collectors (`events_consumed_total`, `sqs_receive_errors_total`, etc.) onto the same registerer `ObservabilityMiddlewares` already initialized, so one `/metrics` scrape serves HTTP + business + events + pg collectors together.
- **Processing (`OffboardingConsumer.Handle` → `OffboardingService.HandleTenantOffboarded`, with dedup helpers in `dedup.go`):**
  1. `env.Type != "" && env.Type != "TenantMembershipsPurged"` → `ackUnknown`: logs, increments `group_mapping_unknown_event_acknowledged_total`, and **`MarkProcessed`s the event id anyway** (not just log-and-ignore) — so a redelivered unknown type can't storm the consumer forever. Requires `env.ID` to itself be a valid UUID; an invalid id on an unknown-typed envelope is a hard error (left on queue).
  2. Parse `env.ID` and `env.TenantID` as UUIDs; either invalid/missing → non-nil error (message stays on queue for redelivery).
  3. `skipDuplicate(ctx, idempotency, metrics, eventID)` — `IsProcessed` check; a hit increments `group_mapping_processed_events_duplicates_total` and returns early (log + `nil`, no cascade re-run). `consumer = "offboarding_consumer"` (hardcoded) is the fixed half of the composite `(event_id, consumer)` key.
  4. Cascade delete: `deptRoleRepo.DeleteTenantMappings`, `tenantRoleRepo.DeleteTenantMappings`, `deptRepo.DeleteTenantMappings` — **three independent statements**, each `DELETE ... WHERE tenant_id = $1` in its own `withTenantTx`, **not** one shared transaction (each is independently idempotent, which is exactly why partial-failure retry is safe).
  5. `cache.InvalidateMappings(ctx, tenantID)` — best-effort.
  6. Only after step 4 returns `nil`: `idempotency.MarkProcessed(ctx, eventID)` (`INSERT ... ON CONFLICT (event_id, consumer) DO NOTHING`). This ordering means a crash mid-cascade leaves the event unmarked, so redelivery safely reruns the (idempotent) cascade — never "mark early, risk silent skip."
- **Idempotency ledger retention:** `processed_events` rows older than 8 days are deleted by an hourly background sweep, `runProcessedEventsCleanup` (`CleanupExpired`, batched `DELETE ... WHERE processed_at < now() - $1::interval`) — not a per-row TTL/expiry column.
- **HTTP endpoints have no idempotency-key support.** There's no `Idempotency-Key` header anywhere in the handlers. GM-2/4/5's "idempotency" is a byproduct of full-replacement reconcile semantics, not request deduplication: submitting the same desired set twice produces zero writes the second time.

# AsyncAPI Contract

**Spec:** `api/asyncapi.yaml` (AsyncAPI 3.0.0), title "Group Mapping & JIT Config Service — Events". Source of truth for the channel binding, message schema, and DLQ/retry semantics. The spec is compiled into the binary via `//go:embed` (`api/embed.go`) — **not** read from disk at runtime; `GET /asyncapi`/`GET /asyncapi.yaml` both serve `api.AsyncAPISpec` directly. `api/embed.go` is the single embed point — a prior hand-synced duplicate copy under the HTTP adapter package was retired (see CHANGELOG); do not reintroduce a second copy.

**Server:** `tenantLifecycleQueue` — SQS, security scheme `iamRole` (IRSA), scoped to `sqs:ReceiveMessage`/`DeleteMessage`/`GetQueueAttributes`/`ChangeMessageVisibility` only on this queue's ARN. No Glue Schema Registry permissions — this service has no Glue client dependency at all.

**Channel `tenant-lifecycle-groupmap-q`:** one message, `TenantMembershipsPurged`. `bindings.sqs` declares `queue.name`, `fifoQueue: false`, `deadLetterQueue.name: tenant-lifecycle-groupmap-q-dlq`, `maxReceiveCount: 5`, `retentionPeriodSeconds: 691200`.

**Operation `receiveTenantMembershipsPurged`:** `action: receive`, tagged `consumed`. Documents the exact processing order from the section above.

**Tags:** `consumed` ("this service is a pure consumer — declares exactly one receive operation and zero send operations") and an empty `published` tag kept for symmetry with sibling IAM services.

**Message `TenantMembershipsPurged`:** `contentType: application/json`, trait `platformEventsEnvelope` — UTF-8 JSON; `data` is plain JSON when the producer runs without a Glue registry, otherwise base64 Glue wire format (`[0x03][0x00][16-byte version UUID]` + JSON) with `dataschema` set, which `GlueDecoder` strips before `Handle`. Payload is the canonical `events.Envelope[json.RawMessage]` (platform-events v1.4.0):

```json
{
  "id": "018f4c3e-a1b2-7000-9d3e-4f8c1a2b3d4e",
  "type": "TenantMembershipsPurged",
  "source": "iam-org-membership",
  "specversion": "1",
  "tenant_id": "a0f2a3c4-1111-4a2b-9c3d-000000000000",
  "time": "2026-08-14T03:15:00Z",
  "data": null
}
```

Required fields: `id`, `type`, `tenant_id`, `time`. Fields actually read by code: `id` (dedup key), `type` (must equal `TenantMembershipsPurged`), `tenant_id` (deletion scope). All other envelope fields (`source`, `specversion`, `trace_id`, `correlation_id`, `subject`, `actor`, `ip_address`, `user_agent`, `dataschema`, `data`) are present in the schema for forward compatibility but unused by this consumer — `data` is always null/empty for this event type. `additionalProperties: true` is intentional; the consumer never calls `DisallowUnknownFields()`.

**Retry / DLQ / replay:** at-least-once delivery; `maxReceiveCount=5` before a poison message moves to the DLQ; `WithDeadLetterHandler` is observability-only and observes the 5th delivery (`WithMaxReceiveCount(4)`). The spec's `x-consumer-behavior` narrative distinguishes transient failures (safe to redrive) from malformed messages (escalate to the producer). **There is no outbox/event store in this service**, so replaying an offboarding past the 8-day DLQ retention window means manually re-running the three `DELETE ... WHERE tenant_id = $1` statements — there is no automated re-derivation path.

**Schema ownership:** `x-consumer-schema-dependency` records that this service does not own or version this schema; a future `TenantMembershipsPurged.v2` would need a new consumer version deployed before the producer's retire-after deadline for `v1`.

**No Glue Schema Registry integration exists in this service** — no registry client, no `GLUE_REGISTRY_*` config, no schema-gov CLI usage. The one Glue-aware piece is the consumer-side `GlueDecoder`, which only strips the self-describing header — no registry lookup. If you're used to `iam-user-profile`'s Glue-header/`schema-gov` machinery, none of it applies here; this service is a pure JSON-envelope SQS consumer with zero outbound publishing.
