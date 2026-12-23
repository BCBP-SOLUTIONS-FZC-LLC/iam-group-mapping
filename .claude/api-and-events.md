# Event routing — all consumption, DLQ publishing, dedup, and metrics through platform-events

Every SQS receive, DLQ forward, Glue decode, inbox-dedup write, and event metric
goes exclusively through `platform-events/v2`. No production or test file imports
the AWS SDK (`github.com/aws/aws-sdk-go-v2/service/sqs`, `/sns`, `/eventbridge`,
`/aws`, `/config`, or the v1 SDK) directly. `golangci-lint` depguard rule
`events-through-platform-events` (`.golangci.yml`) enforces this across all
files. `TestEventsRoutingCompliance` in `compliance_test.go` closes the loop
at unit-test time.

### Complete routing table

| Operation | platform-events API | Where |
|---|---|---|
| **SQS consumer (offboarding)** | `events.NewSQSConsumer(events.SQSConfig{...}, handler, options...)` | `cmd/group-mapping/main.go` |
| **SQS consumer (catalog)** | `events.NewSQSConsumer(events.SQSConfig{...}, handler, options...)` | `cmd/group-mapping/main.go` (conditional on `CATALOG_SQS_QUEUE_URL`) |
| **DLQ publisher** | `events.NewSQSDLQPublisher(events.DLQConfig{...})` | `cmd/group-mapping/main.go` |
| **Consumer options** | `events.WithConcurrency`, `WithMaxReceiveCount`, `WithDeadLetterHandler`, `WithConsumerCodec`, `WithDLQForwarding`, `WithVisibilityTimeout`, `WithHandlerTimeout`, `WithDrainTimeout`, `WithQueueDepthMetrics` | `options.go`, `catalog_consumer.go` |
| **Glue decode** | `events.GlueDecodeCodec{}` via `events.WithConsumerCodec` | Both consumer options (offboarding + catalog) — strips the 18-byte Glue header before `Handle` sees the envelope |
| **Handler type** | `events.Handler` = `func(ctx, events.Envelope[json.RawMessage]) error` | Every consumer `Handle` method and all pipeline wrappers |
| **Envelope type** | `events.Envelope[json.RawMessage]` | Sole envelope type in all `Handle` signatures |
| **DLQ forwarding interface** | `events.DLQPublisher.SendToDLQ` / `ResolveDLQ` | `dlq.go` |
| **Source message recovery** | `events.SourceMessageFromContext(ctx)` | `dlq.go:forward` — retrieves original raw SQS body + attributes |
| **DLQ error types** | `events.ErrDLQNotConfigured`, `ErrDLQInvalidRedrivePolicy`, `ErrDLQInvalidMessage`, `ErrRetryable` | `dlq.go:checkDLQ` / `forward` |
| **DLQ message attributes** | `events.DLQAttrEventType` | `dlq.go:forward` (fallback envelope forwarding) |
| **Inbox dedup store** | `inbox.NewStore(pgPool, consumerName)` | `cmd/group-mapping/main.go` (offboarding consumer only) |
| **Inbox dedup wrapper** | `inbox.Handler(ledger, c.Handle)` via `WithDedup` | `offboarding_consumer.go` — catalog consumer intentionally omits it (invalidation is idempotent) |
| **processed_events schema** | `inbox.ApplySchema` | `internal/adapter/outbound/postgres/migrate.go:RunMigrations` — applied before 0001_init |
| **Event metrics** | `events.InitMetrics(events.MetricsIdentity{...}, gincommon.MetricsRegisterer(), events.WithEventTypes(ConsumedEventTypes...))` | `cmd/group-mapping/telemetry.go:initMetrics` |
| **Pre-registered event types** | `consumer.ConsumedEventTypes` = `[TenantMembershipsPurged, DepartmentCatalogChanged]` | `offboarding_consumer.go` — `TestConsumedEventTypesRegistered` pins this |

**This service publishes zero events.** No event outbox, no SNS producer, no `events.Publisher`. (platform-audit's `pending_audit_entries` is an audit outbox — Audit Log entries delivered over HTTP — not an event outbox.)

**Invariants pinned by tests** (`compliance_test.go`):
- `TestEventsRoutingCompliance` — no AWS SDK imports in any production file
- `TestConsumedEventTypesRegistered` — every handled event type is in `ConsumedEventTypes`
- `TestInboxDedupOnlyInOffboardingConsumer` — `inbox.Handler`/`WithDedup` called exactly 3 times (1 declaration + 1 body + 1 call site), all in the offboarding consumer
- `TestGlueDecodeCodecOnBothConsumers` — `events.GlueDecodeCodec{}` used exactly twice (offboarding options + catalog options)

# API Contract

**All routes under `/api/v1`** for tenant-admin endpoints; one internal route lives at `/internal/...`. They are served by **two listeners** (`router.go`'s `*Router`): `HTTP_PORT` (`Handler()`) serves the tenant-admin API, `/healthz`, `/readyz` and the docs surface — and **not** `/internal/*`; `INTERNAL_HTTP_PORT` (default 8081, `InternalHandler()`) serves GM-I1 and nothing else. The split exists because the tenant-admin API trusts gateway-set identity headers: on one shared port, any caller allowed to reach GM-I1 could also reach `/api/v1` and forge `x-tenant-roles: tenant_owner`. With two ports, NetworkPolicy (L4) grants internal callers the internal port only and the gateway the public port only.

**Three route classes:**
- **Public (tenant-admin) routes** (`/api/v1/tenants/:id/group-mappings/...`) — reached through the gateway with JWT already validated upstream. This service trusts `X-Tenant-Id`/`X-User-Id`/`X-Tenant-Roles` headers, parsed by `gincommon.ProtectedMiddlewares` into a `RequestContext`.
- **Internal route** (`/internal/tenants/:id/group-resolution`, GM-I1) — `INTERNAL_HTTP_PORT` only, mTLS-only network path. No `ProtectedMiddlewares`, no RBAC check in-process at all; tenant isolation is enforced by RLS alone. The network boundary *is* the control.
- **Infra routes** (`/healthz`, `/readyz`, docs surface on `HTTP_PORT`; `/metrics` on `METRICS_PORT`) — unauthenticated (docs surface has its own optional bearer gate, see below).

**Authorization per route:**
- **Public:** every GM-1..GM-6 route requires `requireRoles("tenant_admin", "tenant_owner")` — anything else is `403 forbidden`. GM-5 additionally applies the ownership rule: only a `tenant_owner` may add, change, or remove a `tenant_owner` mapping — a `tenant_admin` may manage `tenant_admin`/`tender_admin` mappings but must leave every `tenant_owner` mapping exactly as it is (`403 ROLE_ASSIGNMENT_FORBIDDEN` otherwise), since each PUT is a full replacement. Each write emits an audit log line (`"group mappings replaced"`, `audit=true`, tenant, user, mapping type, inserted/updated/deleted counts — no group names). Additionally, GM-2/GM-4/GM-5 record one Audit Log (AL-5) entry through platform-audit's outbox: the service attaches a `port.AuditRecord` (`config.group_mapping.*.changed`, action `update`, actor the `x-user-id` subject, metadata `group_names` + `mapping_count`) and the repository's `postgres.Auditor` enqueues it into `pending_audit_entries` inside the same reconcile transaction, so it exists iff the write commits; `auditoutbox.Runner` delivers it later with retries. An empty or non-UUID actor is skipped and counted (`platform_audit_invalid_entries_total{reason="actor"}`), never attributed to the system actor, and never fails the write. Empty `AUDIT_LOG_BASE_URL` disables delivery (entries queue). See `flows-and-concurrency.md`.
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
| GM-5 | `PUT` | `/api/v1/tenants/:id/group-mappings/tenant-roles` | Full-replacement reconcile. `role_id` (UUID from Catalog roles feed, ADR-0009) — **`member`-equivalent always rejected** (`INVALID_ROLE`, 400); a non-owner changing any `tenant_owner` mapping → `403 ROLE_ASSIGNMENT_FORBIDDEN` |
| GM-6 | `GET` | `/api/v1/tenants/:id/group-mappings/tenant-roles` | List every `group → tenant_role` mapping; response items include `role_id` (UUID), `role_name`, `role_display_name` |
| GM-I1 | `POST` | `/internal/tenants/:id/group-resolution` | JIT resolution. Body `{"groups": [...]}`. Returns the subset of the tenant's configured mappings across all three tables whose `keycloak_group_name` matches (case-insensitively) a supplied name (by `domain.GroupKey`). All three tables read in one transaction on one connection. `INTERNAL_HTTP_PORT` only. **Always a live read** — see `flows-and-concurrency.md` |
| — | `GET` | `/healthz` | Liveness — never inspects external dependencies: `200 {"status":"ok"}`, or `503 {"status":"unhealthy","audit_runner":"stalled"}` while platform-audit's outbox runner loop is stalled (`Runner.Alive`; never part of `/readyz`) |
| — | `GET` | `/readyz` | Readiness — gates on **Postgres only** (`503` if it fails; `cmd/group-mapping/readiness.go`'s `dbReadiness`, over pgcommon's `Pool.Health`, reports a saturated pool whose server answered within 10s as ready without pinging; otherwise it pings; every result except that `Saturated && Healthy` shortcut is a real ping and sets `iam_group_mapping_db_up`). Valkey and the Catalog Service are reported `"degraded"` (overall `status: "degraded"`, still `200`); their results are cached 30s. The Catalog check answers without I/O if a fetch succeeded within 10 minutes and none has failed since, otherwise refreshes; any non-200 (incl. 401/403) is unhealthy. All checks run concurrently within a 2s budget |
| — | `GET` | `/metrics` | Prometheus exposition, on a **separate** port (`METRICS_PORT`, default `9090`) |
| — | `GET` | `/`, `/docs` | Docs landing page |
| — | `GET` | `/swagger/*any` | Interactive Swagger UI (BCBP dark theme), generated via `make swag` |
| — | `GET` | `/asyncapi` | Browsable AsyncAPI catalog, split into Published/Consumed sections (only Consumed has content) |
| — | `GET` | `/asyncapi.yaml` | Raw AsyncAPI 3.0 spec |

**Request/response DTO shapes (`internal/adapter/inbound/http/dto.go`):**
- GM-2/GM-4/GM-5 envelope: `mappings` is `binding:"required,max=500,dive"` — a missing, misspelled, or `null` key is `400 VALIDATION_FAILED` (a PUT must never implicitly delete everything; send an explicit `[]` for that), and more than 500 entries is a 400. `keycloak_group_name` is trimmed and NFC-normalized on write; duplicate keys in one body are rejected case-insensitively by `domain.GroupKey` (400). Unknown JSON fields are ignored deliberately (clients round-trip GET DTOs).
- GM-1/GM-2: `{"mappings":[{"keycloak_group_name","role_code"}]}` (both `binding:"required"`); response item adds `id, tenant_id, record_version, created_at, updated_at`.
- GM-3/GM-4: `{"mappings":[{"keycloak_group_name","department_id"}]}` — `department_id` is a **string**, parsed via `uuid.Parse` in `fromDeptMappingInput` (a malformed UUID is a `400 INVALID_REQUEST`, never silently zeroed).
- GM-5/GM-6: request body `{"mappings":[{"keycloak_group_name","role_id"}]}` — `role_id` is a UUID (Catalog roles feed, ADR-0009). Response items include `role_id` (UUID), `role_name`, and `role_display_name` in addition to the standard envelope fields.
- GM-I1: request `{"groups": [...]}` (`binding:"required,max=1000"`; names are trimmed/NFC-normalized, de-duped by `domain.GroupKey`, and names over 255 bytes dropped before lookup); response `{"dept_mappings":[...], "dept_role_mappings":[...], "tenant_role_mappings":[...]}` — the one response that is **not** the generic `{"mappings":[...]}` envelope, since it spans all three tables. All three arrays are always emitted as `[]`, never `null` (`domain.NewGroupResolution()` guarantees this).

**Request hardening:** `maxBodySize()` caps POST/PUT/PATCH bodies at 1 MiB. `requireJSONContentType()` rejects a non-`application/json` body on GM-2/GM-4/GM-5/GM-I1 with **415**. `engine.HandleMethodNotAllowed = true` returns **405** (not 404) for a wrong verb on a known path. gincommon's `Config.RequestTimeout` (15s, inside `ObservabilityMiddlewares`) covers the whole request including DB/cache/catalog round-trips; `http.Server.ReadTimeout` (10s) bounds the body read itself, which that context cannot interrupt.

**Error envelope shape:** RFC 9457 Problem Details — `Content-Type: application/problem+json`, written only by `platform-gincommon/v2` (`gincommon.AbortWithProblem`):

```json
{
  "type":       "https://errors.company.com/iam-group-mapping/department-not-in-catalog",
  "title":      "Department Not In Catalog",
  "status":     422,
  "detail":     "department(s) not found or inactive in catalog: …",
  "instance":   "/api/v1/tenants/…/group-mappings/departments",
  "traceId":    "…",
  "errorCode":  "DEPARTMENT_NOT_IN_CATALOG",
  "tenantId":   "…",
  "timestamp":  "…"
}
```

Error codes (`internal/core/domain/errors.go` → `internal/adapter/inbound/http/errors.go`'s `domainTypes`/`respondDomainError`):

| `errorCode` | Status | Meaning |
|------|--------|---------|
| `INVALID_ROLE` | 400 | GM-5: `role_id` resolves to the `member` platform role (non-assignable per `CatalogRole.IsAssignable()`) — rejected at the service layer by `validateRoles` via the `gm:roles` cache. The old DB `chk_gtrm_no_member` CHECK on `role_code` is removed by migration 0004 (ADR-0009) |
| `INVALID_REQUEST` | 400 | A malformed `:id` tenant UUID or an invalid field value (unknown role/dept role, non-UUID `department_id`, bad or duplicate `keycloak_group_name`) |
| `ROLE_ASSIGNMENT_FORBIDDEN` | 403 | A non-`tenant_owner` caller added, changed, or removed a `tenant_owner` group mapping (GM-5) |
| `MAPPING_CONFLICT` | 409 | Concurrent write to the same tenant+table: `PG_LOCK_TIMEOUT` expired on the reconcile advisory lock (`lockTenantTable`), a residual `23505 unique_violation`, or a `40P01`/`40001` that exhausted the write retries (`wrapConnErr`) — retryable |
| `DEPARTMENT_NOT_IN_CATALOG` | 422 | A `department_id` doesn't exist or isn't active in the Catalog Service |
| `CATALOG_SERVICE_UNAVAILABLE` | 503 | Catalog Service unreachable AND the local `gm:departments` cache is cold — write fails closed |
| `DB_UNAVAILABLE` | 503 | A Postgres connectivity/resource error (SQLSTATE class 08/53/57/58, excluding `query_canceled`), a `55P03` lock timeout outside the reconcile lock, or a closed pool (`pgcommon.IsPoolClosed`, `wrapConnErr` in `tenanttx.go`) |
| `REQUEST_TIMEOUT` | 503 | A per-transaction `statement_timeout` cancellation (`57014`) or the request deadline expiring (`context.DeadlineExceeded`) — checked before the conflict codes, so a deadline that expires during a retry backoff is 503, not 409. Counted in `iam_group_mapping_request_timeouts_total{route}` |
| `CLIENT_CLOSED_REQUEST` | 499 | The client canceled the request — info log only, no 500, kept out of 5xx SLOs |
| `VALIDATION_FAILED` | 400 | *(platform)* `gincommon.ShouldBindJSON` rejected the body — empty/malformed JSON or a failed `binding:` tag; field failures in `validationErrors` |
| `PAYLOAD_TOO_LARGE` | 413 | *(platform)* Body over the 1 MiB `maxBodySize` cap |
| `UNAUTHORIZED` | 401 | *(platform)* Missing/invalid `RequestContext`, or docs bearer-token gate failure |
| `FORBIDDEN` | 403 | *(platform)* Role check or `requireOwnTenant` mismatch |
| `UNSUPPORTED_MEDIA_TYPE` | 415 | *(platform)* Non-`application/json` body on a POST/PUT/PATCH route with `requireJSONContentType` |
| `NOT_FOUND` / `METHOD_NOT_ALLOWED` | 404 / 405 | *(platform)* Unknown route (`engine.NoRoute`) / known path, wrong verb (`engine.NoMethod`) |
| `INTERNAL_ERROR` | 500 | *(platform)* Any error with no mapped domain code (logged with cause and `trace_id`; no `detail`) |

Business codes are registered once with `problem.MustType("iam-group-mapping", …)` in `internal/adapter/inbound/http/errors.go` (`domainTypes`, keyed by `domain.ErrCode*`): fixed status, `errorCode` = the domain code uppercased, `detail` = the domain error's message. *(platform)* rows are `platform-gincommon/v2` types.

**No optimistic locking / concurrency headers on writes.** `record_version` is returned in every response but is a pure audit column bumped by the `touch_row()` DB trigger — no endpoint accepts an `expected_version` or does a `WHERE record_version = $n` compare. Concurrent PUTs to the same tenant+table serialize via a transaction-scoped per-tenant advisory lock (`pg_advisory_xact_lock`), not via version headers; a waiter that exceeds `PG_LOCK_TIMEOUT` gets `409 MAPPING_CONFLICT`. See `flows-and-concurrency.md`.

# Caching

**Cache:** Valkey via `go-redis/v9` (`internal/adapter/outbound/valkey/`).

| Key | Value | TTL | Populated by | Invalidated by |
|-----|-------|-----|---------------|-----------------|
| `gm:departments` | Catalog Service department list (`[{id,code,name,is_active}]`) | 600 s | `catalogclient.Client.refresh()` on a miss (`singleflight`-collapsed; 8 MiB body cap), or when a cached list rejects an ID (one refetch) | By `CatalogConsumer.Handle` on `DepartmentCatalogChanged` (`cache.InvalidateDepartments`, when `CATALOG_SQS_QUEUE_URL` is set — GM-OMA-12 fix); a Valkey error is logged as a warning and the 600s TTL self-heals; otherwise relies purely on TTL expiry |
| `gm:mappings:{tenant}:local` | `{dept_mappings, dept_role_mappings, tenant_role_mappings}` snapshot for the tenant | 120 s | `GroupMappingService.mappingsSnapshot` on a miss (`loadFullSnapshot` → `SetMappings`) | `invalidateMappingsCache` after every successful GM-2/GM-4/GM-5 write, and after the `TenantMembershipsPurged` cascade — writes a 15s `__invalidated__` fence rather than `DEL`; best-effort (failure is logged, not fatal; short TTL self-heals). The write path's invalidation runs detached from request cancellation (`context.WithoutCancel`, 1s per attempt, one retry) and counts a final failure in `iam_group_mapping_cache_invalidation_failures_total` |

**GM-1/GM-3/GM-6 read this cache. GM-I1 deliberately never does.** `ResolveGroups` (GM-I1) calls `port.GroupResolver.ResolveGroups` (`postgres.GroupResolutionRepository` — the three SQL-filtered lookups, `group_key = ANY($2)`, in one transaction) and never touches `cache.GetMappings`/`SetMappings`. This is documented explicitly in `internal/core/port/cache.go`'s port comment (LLD §6.2, invariant GM-D3): the JIT resolution path must always reflect the current DB state, since it drives login-time authorization decisions elsewhere.

**Cache-aside read (GM-1/3/6):**
```
GET gm:mappings:{tenant}:local
  hit  → return cached snapshot (the __invalidated__ fence counts as a miss)
  miss → loadFullSnapshot (concurrent GetMappings across all 3 repos, via errgroup)
       → SetMappings (back-fill, 120s TTL, SET NX — never overwrites a fence)
       → return
```

**Invalidation:** best-effort, after the write's transaction has already committed (never before — pre-commit invalidation would race with a concurrent read and re-populate stale data). It `SET`s a 15s `__invalidated__` fence instead of `DEL`: combined with `SET NX` on back-fill, a reader that missed, loaded a pre-write snapshot, and only then tries to populate can't overwrite the fence (a plain `DEL` allowed that, serving stale admin reads for the full 120s). Reads within 15s after a write therefore aren't cached. The write path runs it on `context.WithoutCancel(ctx)` with a 1s timeout per attempt and one retry — a client disconnecting after commit used to skip the fence (go-redis fails fast on a done context) and leave stale admin reads for the full 120s; a final failure increments `iam_group_mapping_cache_invalidation_failures_total`. Cache unavailability degrades latency, not correctness — every write is safe to serve from Postgres directly.

# Events

## Consuming — `DepartmentCatalogChanged` (optional, catalog-groupmap-q)

- **Queue:** `catalog-groupmap-q` (SQS, SNS fan-out from iam-catalog-admin), configured via `CATALOG_SQS_QUEUE_URL`. Optional — when unset, `gm:departments` relies solely on its 600s TTL for invalidation.
- **Wiring** (`cmd/group-mapping/main.go`): `catalogHandler := consumeradapter.NewCatalogConsumer(cache, metrics, logger, tracer)` then `events.NewSQSConsumer(..., catalogHandler.Handle, consumeradapter.CatalogOptions(cfg.CatalogSQSVisibilityTimeout, logger, metrics)...)`. `CatalogOptions(visibilityTimeout, logger, metrics)` = `WithConcurrency(1)`, `WithMaxReceiveCount(catalogDLQObserveReceiveCount=4)`, `WithDeadLetterHandler(catalogDeadLetterHandler)`, `WithConsumerCodec(events.GlueDecodeCodec{})`, `WithVisibilityTimeout(visibilityTimeout)`, `WithHandlerTimeout(10s)`, `WithDrainTimeout(12s)`. No `WithDLQForwarding`, no inbox dedup. `catalogDeadLetterHandler`: logs, counts `dead_lettered_messages_total{reason="retries_exhausted"}`, returns error (leaves for SQS redrive — `catalog-groupmap-q-dlq` is the backstop).
- **Handler** (`catalog_consumer.go`): Unknown event types are silently acked (logged + `RecordUnknownEventAcknowledged`). Invalid `env.ID` UUID → error (SQS redelivers). Valid `DepartmentCatalogChanged` → `cache.InvalidateDepartments(ctx, 2s timeout)` — best-effort; a Valkey error is logged as a warning and the 600s TTL self-heals. Returns nil on success or Valkey error (both acked). Counter: `iam_group_mapping_catalog_invalidations_total{result}`, pre-initialized at 0 for `success`/`error`.
- **No inbox dedup:** deleting `gm:departments` twice is idempotent — the DB round-trip adds no safety and only wastes latency.
- **No schema validation:** the payload is only used for structured logging; the invalidation triggers on any `DepartmentCatalogChanged` regardless of payload content.

## Consuming — `RoleCatalogChanged` (optional, catalog-groupmap-roles-q, ADR-0009)

- **Queue:** `catalog-groupmap-roles-q` (SQS, SNS fan-out from iam-catalog-admin), configured via `CATALOG_ROLES_SQS_QUEUE_URL`. Optional — when unset, `gm:roles` relies solely on its 600s TTL for invalidation.
- **Wiring** (`cmd/group-mapping/main.go`): `rolesHandler := consumeradapter.NewRolesConsumer(cache, metrics, logger, tracer)` then `events.NewSQSConsumer(..., rolesHandler.Handle, consumeradapter.RolesOptions(cfg.CatalogRolesSQSVisibilityTimeout, logger, metrics)...)`. Same option set as `CatalogOptions` (Concurrency=1, GlueDecodeCodec, 10s handler timeout, 12s drain, no DLQ forwarding). Both optional consumers are stopped concurrently on SIGTERM to stay within the Kubernetes grace budget.
- **Handler** (`roles_consumer.go`): Unknown event types are silently acked. Invalid event ID → error (SQS redelivers). Payload with malformed or nil-UUID `tenant_id` → warn + metric error + ack (not retried — same bytes fail again; cache self-heals on TTL). Valid `RoleCatalogChanged` with non-null `tenant_id` → `cache.InvalidateRoles(ctx, tenantID, 2s timeout)`. Null `tenant_id` (platform-default role change) → invalidates the nil-UUID sentinel key. Counter: `iam_group_mapping_roles_invalidations_total{result}`, pre-initialized at 0.
- **No inbox dedup:** invalidating `gm:roles` twice is idempotent.
- **IRSA requirement:** the pod's IRSA role must grant `sqs:ReceiveMessage`, `sqs:DeleteMessage`, `sqs:ChangeMessageVisibility` on the `catalog-groupmap-roles-q` ARN before enabling this consumer (`deploy/iam/policy.json` — `ConsumeCatalogRolesQueue` statement).

## Publishing — none

**This service publishes zero events.** There is no event outbox, no SNS/EventBridge producer, no event-publisher port anywhere in this codebase. Its one outbox table, platform-audit's `pending_audit_entries`, carries Audit Log (AL-5) entries for GM-2/GM-4/GM-5 and the purge cascade and is delivered to iam-audit-log over HTTP by `auditoutbox.Runner` — nothing reaches the event bus. `api/asyncapi.yaml`'s top-level description states this explicitly, and it is restated in `main.go`'s and `offboarding_consumer.go`'s package docs. The AsyncAPI spec's `published` tag exists purely for structural symmetry with sibling IAM services and carries zero messages today. **Do not add a publisher without updating the AsyncAPI spec's `published` tag and this doc.**

## Consuming — two events: `TenantMembershipsPurged` and `DepartmentCatalogChanged`

- **Queue:** `tenant-lifecycle-groupmap-q` (SQS), configured via `SQS_QUEUE_URL`. **DLQ:** `tenant-lifecycle-groupmap-q-dlq`, `maxReceiveCount=5`, 14-day retention (1209600 s); the source queue keeps messages 8 days (691200 s), visibility timeout 60s.
- **Wiring** (`cmd/group-mapping/main.go`): `handler, err := offboardingConsumer.Pipeline(ctx, PipelineConfig{Ledger: inboxStore, Validator: NewSchemaValidator(), DLQ: events.NewSQSDLQPublisher(...), QueueURL})` (an error fails startup: "build consumer pipeline"), then `events.NewSQSConsumer(events.SQSConfig{QueueURL, Region, MaxMessages:10, WaitSeconds:20}, handler, consumeradapter.Options(Settings{Concurrency (CONSUMER_CONCURRENCY, 4), VisibilityTimeout (SQS_VISIBILITY_TIMEOUT, 60s), HandlerTimeout (SQS_HANDLER_TIMEOUT, 30s), DrainTimeout (SQS_DRAIN_TIMEOUT, 35s), DLQ}, logger, metrics)...)`. From the outside in, `Pipeline` (`pipeline.go`) runs: DLQ routing (`dlq.go`: a permanent reject is forwarded to the RedrivePolicy DLQ on first delivery and acked), then `rejectMalformed` + `validateConsumed` (embedded schemas), then the inbox dedup, then `Handle`. It records no Tier 1 metrics — `platform_messages_*`, `platform_retry_total`, `platform_dlq_messages_total` and `platform_duplicate_messages_total` are platform-events' own, recorded around the handler. `Options` (`internal/adapter/inbound/consumer/options.go`) = `WithConcurrency`, `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(DeadLetterHandler(logger, metrics, forwarding))`, `WithConsumerCodec(events.GlueDecodeCodec{})`, `WithVisibilityTimeout`/`WithHandlerTimeout`/`WithDrainTimeout`, and `events.WithDLQForwarding(dlq)`. With forwarding, platform-events forwards (raw body + attributes) a body that is not a valid envelope (`DLQReason` "malformed message body: ..."; logged as "sqs: message body is not a valid event envelope" with `body_bytes`/`body_sha256` only — bodies are never logged, read them from the DLQ) and the 5th delivery after `DeadLetterHandler` succeeds ("receive count N exceeded consumer max receive count 4"), deleting the source only once the forward succeeds; SQS redrive remains the backstop. **`GlueDecodeCodec`** strips the Glue header iam-org-membership adds when its registry is configured — platform-events decodes `data` *before* `Handle` whenever `dataschema` is set, so without it every such message failed decode into the DLQ; it needs no Glue client or permission. The dead-letter handler logs and counts `iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}`; with forwarding it returns nil so platform-events forwards the message to the DLQ (`platform_dlq_messages_total{reason="max_receive_count"}`), and without it (tests) it returns an error, leaving the move to SQS's redrive. It fires on the **5th and last** delivery: platform-events calls it only when the receive count *exceeds* `WithMaxReceiveCount`, and SQS never makes a 6th delivery, so the old value `5` meant it never fired at all (proven by `test/integration/consumer_floci_test.go`). `SQS_VISIBILITY_TIMEOUT` must equal the queue's own `VisibilityTimeout` (60s); platform-events extends visibility while a message is still processing. `events.InitMetrics(events.MetricsIdentity{Domain, Service, Environment}, gincommon.MetricsRegisterer(), events.WithEventTypes(consumer.ConsumedEventTypes...))` is called alongside `pgmetrics.InitWithIdentity(...)` (same identity, same registerer) to register `platform-events`' own consume-side Prometheus collectors onto the same registerer `ObservabilityMiddlewares` already initialized, so one `/metrics` scrape serves HTTP + business + events + pg collectors together.
- **Permanent rejects** (`dlqReason`, `dlq.go`) fail the same way on every delivery, so they skip the retry budget. The reasons are `schema_violation` (`ErrSchemaViolation`: `data` fails the embedded schema), `malformed_envelope` (`ErrMalformedEnvelope`: empty type, non-UUID id or tenant_id), `payload_mismatch` (`ErrPayloadMismatch`: `data` is not an object, or its `tenant_id` differs from the envelope's) and `stale_purge` (`ErrStalePurge`). Each is forwarded through platform-events' `DLQPublisher.SendToDLQ` to the DLQ named by the queue's `RedrivePolicy`, which `ResolveDLQ` resolves once at startup. The body is the ORIGINAL SQS message (`events.SourceMessageFromContext`: raw body, still Glue-framed with `dataschema` when the producer used its codec, plus the original attributes such as `traceparent`); only if the original is unavailable or the DLQ rejects it as `ErrDLQInvalidMessage` does it fall back to the decoded envelope with `dataschema` cleared (a non-JSON `data` then travels as a JSON string). platform-events adds `DLQReason`, `EventType`, `OriginalQueue`, `FailedAt` and `ConsumerName`. The source message is then acked and counted as `iam_group_mapping_dead_lettered_messages_total{reason}` (platform-events records it as `platform_dlq_messages_total{reason="explicit"}`). At startup a missing or malformed RedrivePolicy (`ErrDLQNotConfigured`/`ErrDLQInvalidRedrivePolicy`) fails startup; any other `ResolveDLQ` error is logged and routing stays on (`SendToDLQ` re-resolves lazily). If `SendToDLQ` fails, the original error is returned and the message takes the normal retry-then-redrive path.
- **Consumed-schema validation** (`validateConsumed`, `schema_validator.go`) checks `data` against `internal/adapter/inbound/consumer/schemas/*.json`, embedded via `//go:embed` and extracted from `api/asyncapi.yaml` by `make extract-schemas`. It makes no Glue call. A type with no schema (`ErrNoSchema`) passes through to Handle's acknowledge-unknown path. An empty or `null` `data` is a violation: the producer's schema requires `tenant_id`.
- **Processing (`inbox.Handler` (platform-events, via `OffboardingConsumer.WithDedup`) → `OffboardingConsumer.Handle` → `OffboardingService.HandleTenantOffboarded`):**
  1. `inbox.Handler(ledger, c.Handle)` — `IsProcessed` check first (an invalid id was already refused by `rejectMalformed`); a hit increments `platform_duplicate_messages_total{queue,event_type}` (platform-events) and returns `nil` (acked, no cascade re-run). `consumer = "offboarding_consumer"` (`consumeradapter.ConsumerName`) is the fixed half of the composite `(event_id, consumer)` key.
  2. `env.Type != "TenantMembershipsPurged"` (non-empty) → the unknown-type branch of `Handle`: logs, increments `iam_group_mapping_unknown_event_acknowledged_total`, and returns `nil`, so the inbox records the event id anyway (not just log-and-ignore) — a redelivered unknown type can't storm the consumer forever.
  3. Parse `env.ID` and `env.TenantID` as UUIDs; either invalid/missing → `ErrMalformedEnvelope` (forwarded to the DLQ). A payload `data.tenant_id` differing from the envelope's → `ErrPayloadMismatch` (forwarded).
  3a. `env.Timestamp` (`time`) older than 8 days (`maxEventAge`, equal to the `processed_events` retention) → `ErrStalePurge`, forwarded to the DLQ (paging `GroupMappingPurgeMessageDeadLettered`) instead of being replayed: past that window its dedup record may be gone, and a late redrive could wipe a tenant re-onboarded under the same id since. A zero/missing timestamp is accepted, and ids listed in `STALE_PURGE_OVERRIDE_EVENT_IDS` are let through.
  4. `HandleTenantOffboarded(ctx, tenantID, port.PurgeEvent{ID: env.ID, OccurredAt: env.Timestamp})` → `TenantPurgeRepository.PurgeTenantMappings`: **one** `withTenantTx` that, per table (dept_role, tenant_role, dept), takes the same per-tenant advisory lock PUTs take and runs `DELETE ... WHERE tenant_id = $1`, then enqueues the `config.group_mapping.purged` audit entry (action `delete`, system actor, metadata `event_id` + per-table deleted counts, key `NewKeyStrict("purged", event_id)`, `occurred_at` = the envelope's `time`, or the processing time with a WARN when absent). Deletes and audit entry commit or roll back together (previously three separate transactions); the cascade is idempotent, so a failure is retried in full, and a redelivery enqueues the same audit key — a no-op while pending, an idempotent replay at Audit Log after delivery.
  5. `cache.InvalidateMappings(ctx, tenantID)` — best-effort.
  6. Only after `Handle` returns `nil`: `inbox.Handler` calls `Store.MarkProcessed(ctx, eventID)` (`INSERT ... ON CONFLICT (event_id, consumer) DO NOTHING`). This ordering means a crash mid-cascade leaves the event unmarked, so redelivery safely reruns the (idempotent) cascade — never "mark early, risk silent skip."
- **Idempotency ledger retention:** `processed_events` rows older than 8 days are deleted by a background sweep (once at startup after up to 1 minute of jitter, then hourly), `runProcessedEventsCleanup` (`inbox.Store.Prune`, batched `DELETE ... WHERE consumer = $1 AND processed_at < now() - make_interval(secs => $2)`) — not a per-row TTL/expiry column.
- **HTTP endpoints have no idempotency-key support.** There's no `Idempotency-Key` header anywhere in the handlers. GM-2/4/5's "idempotency" is a byproduct of full-replacement reconcile semantics, not request deduplication: submitting the same desired set twice produces zero writes the second time.

# AsyncAPI Contract

**Spec:** `api/asyncapi.yaml` (AsyncAPI 3.0.0), title "Group Mapping & JIT Config Service — Events". Source of truth for the channel binding, message schema, and DLQ/retry semantics. The spec is compiled into the binary via `//go:embed` (`api/embed.go`) — **not** read from disk at runtime; `GET /asyncapi`/`GET /asyncapi.yaml` both serve `api.AsyncAPISpec` directly. `api/embed.go` is the single embed point — a prior hand-synced duplicate copy under the HTTP adapter package was retired (see CHANGELOG); do not reintroduce a second copy.

**Server:** `tenantLifecycleQueue` — SQS, security scheme `iamRole` (IRSA). The grants are `sqs:ReceiveMessage`/`DeleteMessage`/`ChangeMessageVisibility`/`GetQueueAttributes` on this queue, and `sqs:GetQueueAttributes`/`GetQueueUrl`/`SendMessage` on its DLQ — the backlog read feeds `platform_dlq_depth` (`SQS_QUEUE_DEPTH_INTERVAL`), the send forwards permanent rejects, malformed bodies and last deliveries (`deploy/iam/policy.json`). There are no Glue Schema Registry permissions: this service has no Glue client dependency at all.

**Channel `tenant-lifecycle-groupmap-q`:** one message, `TenantMembershipsPurged`. `bindings.sqs` declares `queue.name`, `fifoQueue: false`, `deadLetterQueue.name: tenant-lifecycle-groupmap-q-dlq`, `maxReceiveCount: 5`, `retentionPeriodSeconds: 691200`.

**Operation `receiveTenantMembershipsPurged`:** `action: receive`, tagged `consumed`. Documents the exact processing order from the section above.

**Tags:** `consumed` ("this service is a pure consumer — declares exactly one receive operation and zero send operations") and an empty `published` tag kept for symmetry with sibling IAM services.

**Message `TenantMembershipsPurged`:** `contentType: application/json`, trait `platformEventsEnvelope` — UTF-8 JSON; `data` is plain JSON when the producer runs without a Glue registry, otherwise base64 Glue wire format (`[0x03][0x00][16-byte version UUID]` + JSON) with `dataschema` set, which `GlueDecodeCodec` strips before `Handle`. The message **payload is `data`**, `TenantMembershipsPurgedPayload`:

```json
{ "tenant_id": "a0f2a3c4-1111-4a2b-9c3d-000000000000", "actor_id": "00000000-0000-0000-0000-000000000001" }
```

`tenant_id` (uuid) is required and `actor_id` (uuid) is optional. The schema is open (`additionalProperties: true`) and identical to the producer's `tenant_memberships_purged.json` in iam-org-membership. Keep them in step: a constraint the producer doesn't have would reject real purges. It is embedded (`make extract-schemas`) and validated before `Handle`. The canonical `events.Envelope[json.RawMessage]` (platform-events/v2) is documented separately as `components/schemas/PlatformEventsEnvelope`, which schema-gov does not extract because it isn't named `*Payload`. The envelope fields read by code are `id` (dedup key), `type` (must equal `TenantMembershipsPurged`), `tenant_id` (deletion scope) and `time` (stale-purge guard), plus `data.tenant_id` (cross-check). The consumer never calls `DisallowUnknownFields()`.

**Retry / DLQ / replay:** at-least-once delivery. A permanent reject is forwarded to the DLQ on first delivery, with `DLQReason` set. A body that is not a valid envelope is forwarded by platform-events on first delivery. Anything else gets `maxReceiveCount=5` deliveries: `WithDeadLetterHandler` observes the 5th (`WithMaxReceiveCount(4)`; `reason="retries_exhausted"`) and platform-events forwards it to the DLQ; SQS's redrive is the backstop. The spec's `x-consumer-behavior` narrative distinguishes transient failures (safe to redrive) from malformed messages (escalate to the producer). **There is no event outbox/event store in this service**, and the consumer itself refuses envelopes older than 8 days (a redrive of an old DLQ'd purge fails again by design — confirm the purge still applies, then allow that exact event id via `STALE_PURGE_OVERRIDE_EVENT_IDS` and redrive it; `docs/runbooks.md`, "Stale TenantMembershipsPurged refused"). There is no automated re-derivation path beyond that override.

**Schema ownership:** `x-consumer-schema-dependency` records that this service does not own or version this schema; a future `TenantMembershipsPurged.v2` would need a new consumer version deployed before the producer's retire-after deadline for `v1`.

**No Glue Schema Registry integration exists in this service.** There is no registry client, no `GLUE_REGISTRY_*` config, and nothing registered, so there is no `schema-registry.yml` job and no deploy-ordering dependency on Glue. The Glue-aware pieces are the consumer-side `GlueDecodeCodec`, which only strips the self-describing header with no registry lookup, and local schema-gov use: `make extract-schemas` / `make schema-validate` (Docker, `SCHEMA_GOV_IMAGE`, platform-schemagov 0.4) derive and check the consumed data schema that `validateConsumed` embeds. Never hand-edit `internal/adapter/inbound/consumer/schemas/*.json`.
