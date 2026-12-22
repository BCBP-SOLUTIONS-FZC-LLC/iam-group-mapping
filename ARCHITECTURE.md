# Architecture

This document describes how `group-mapping-jit-config` is built internally: its Clean Architecture layers, its two request flows (tenant-admin configuration and internal JIT resolution), how Row-Level Security is enforced end to end, and how it consumes — but never publishes — events.

For the public contract (endpoints, request/response shapes, environment variables, local dev) see [README.md](README.md). For extending the service and the PR process see [CONTRIBUTING.md](CONTRIBUTING.md).

## Mental model, in one paragraph

`group-mapping-jit-config` is the system of record for three small tenant-scoped tables — `group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings` — that map an IdP (Keycloak) group name to a department/role for a tenant. It exposes six tenant-admin configuration endpoints (GM-1..GM-6, full-replacement reconcile semantics on every `PUT`, cache-aside reads backed by Valkey) and one internal, mTLS-only endpoint (GM-I1, on its own listener, `INTERNAL_HTTP_PORT`) that other services call at login/token-issuance time to resolve a caller's IdP groups into department/role assignments — GM-I1 is deliberately never cached, always a live read (GM-D3). It stores no memberships and makes no authorization decisions itself — it just answers "given these group names, what departments/roles do they map to for this tenant?" It consumes two events: `TenantMembershipsPurged` (cascade-deletes a tenant's mappings on offboarding) and `DepartmentCatalogChanged` (invalidates the `gm:departments` cache so GM-4 validates against fresh catalog data — optional when `CATALOG_SQS_QUEUE_URL` is set). It publishes zero events. GM-2/GM-4/GM-5 PUT handlers fire best-effort AL-5 audit entries to the Audit Log service (optional when `AUDIT_LOG_BASE_URL` is set), never blocking or rolling back a write.

## Layer model

```mermaid
graph TD
    subgraph cmd["Composition Root  —  cmd/group-mapping/"]
        main["main.go\nbuild the shared gincommon-backed logger · pgcommon.ConfigFromEnv() + pgcommon.Pool\n(migrations applied in-process via pgmigrate.Runner) + Valkey client + Catalog Service client\nbuildAudit: CheckEnqueueAccess(app pool) · auditoutbox.Enqueuer → postgres.Auditor · auditoutbox.Runner on the audit_drainer pool (AUDIT_DRAINER_DATABASE_URL)\nrouter: Handler() on HTTP_PORT, InternalHandler() (GM-I1 only) on INTERNAL_HTTP_PORT\nSQS consumers: offboarding (always) + catalog (optional, CatalogOptions(CATALOG_SQS_VISIBILITY_TIMEOUT, logger, metrics))\nbackground: runProcessedEventsCleanup (startup sweep after ≤1m jitter, then hourly) + audit outbox Runner\ngraceful shutdown: HTTP+internal 20s → SQS 35s (∥ audit Runner.Stop ≤10s) → catalog 12s → audit drainer pool 2s → pool 10s ≤ 84s (+5s preStop; grace=90s, 6s margin)"]
        config["config.go\nenv-driven config (non-Postgres settings), errors.Join of every problem:\nmissing CATALOG_SERVICE_BASE_URL / SQS_QUEUE_URL, invalid booleans (ParseBool),\nunknown ENVIRONMENT, PG_BOUNCER_MODE=false, clashing ports, lock ≥ statement timeout,\nbad SQS_* timeouts, no MIGRATION_DATABASE_URL while migrating"]
        readiness["readiness.go\ndbReadiness — /readyz Postgres Pinger via pgcommon Pool.Health:\nsaturated pool answered within 10s = ready without a ping, real pings feed iam_group_mapping_db_up"]
        swagger_info["swagger_info.go\nSwaggo API metadata annotations"]
    end

    subgraph adapters_in["Inbound Adapters  —  internal/adapter/inbound/"]
        http_h["http/\nhandler_dept_roles · handler_dept_mappings\nhandler_tenant_roles · handler_resolution · handler_health\nrouter.go — RBAC, RLS-friendly context, docs surface\nswagger_theme.go · swagger_initializer.go · asyncapi_catalog.go\n(BCBP-themed Swagger UI + AsyncAPI event catalog)"]
        consumer["consumer/\nOffboardingConsumer (events.Handler) · Pipeline (DLQ routing, checks)\nplatform-events inbox dedup via processed_events\nCatalogConsumer (optional, DepartmentCatalogChanged → cache.InvalidateDepartments)"]
    end

    subgraph adapters_out["Outbound Adapters  —  internal/adapter/outbound/"]
        postgres["postgres/\nGroupDeptRoleRepository · GroupTenantRoleRepository\nGroupDeptRepository · GroupResolutionRepository (GM-I1, one tx)\nTenantPurgeRepository (purge cascade, one tx) · Auditor (audit.go → pending_audit_entries)\nall tenant-scoped repos go through withTenantTx\nmigrations/ (embedded) · migrate.go (RunMigrations) · logger_adapter.go"]
        valkey["valkey/\nCache (go-redis/v9)\ngm:departments (600s) · gm:mappings:{tenant}:local (120s)"]
        catalogclient["catalogclient/\nClient — Catalog Service HTTP integration\nCache-Aside department validation (GM-4)\nforwards traceparent + x-request-id"]
    end

    subgraph docs_swagger["Generated Docs  —  docs/swagger/"]
        swaggerdocs["swagger.json / swagger.yaml / docs.go\noutput of `make swag` from handler annotations"]
    end

    subgraph api_pkg["Event Contract  —  api/"]
        api["asyncapi.yaml — hand-maintained AsyncAPI 3.0 spec, single source of truth\nembed.go — //go:embed asyncapi.yaml → AsyncAPISpec\n(mirrors iam-tender-acl's api/embed.go; no second, hand-synced copy)"]
    end

    subgraph core["Core  —  internal/core/"]
        service["service/\nGroupMappingService — GM-1..GM-6, GM-I1\nOffboardingService — cascade delete on TenantMembershipsPurged"]
        port["port/\nGroupDeptRoleRepository · GroupTenantRoleRepository\nGroupDeptRepository · GroupResolver · Cache · CatalogClient\nTenantMappingsPurger · AuditRecord (WithAuditRecord)\nTenantOffboardingService"]
        domain["domain/\nGroupDeptRoleMapping · GroupTenantRoleMapping\nGroupDeptMapping · GroupResolution · DepartmentValidity\nDeptRole / TenantRole enums · DomainError\nReconcile[T any](current, desired, key) — generic diff algorithm\nGroupKey — NFC + Unicode case folding, the single match key"]
    end

    subgraph observability_grp["Cross-cutting  —  internal/observability/"]
        observability["observability/\nMetrics — the twelve iam_group_mapping_* collectors (gincommon constructors)\nlogging / tracing facades over platform-gincommon\nlog field-name constants (trace_id, request_id, tenant_id, user_id)"]
    end

    subgraph tests["Tests  —  test/"]
        unit["unit tests beside production code\n(internal/core/domain, internal/core/service, adapters)"]
        rls["rls/\nRLS policy enforcement (testcontainers)"]
        integration["integration/\ncross-layer tests (testcontainers)"]
        e2e["e2e/\nfull HTTP-stack request flows (testcontainers)"]
    end

    main        --> http_h
    main        --> consumer
    main        --> postgres
    main        --> valkey
    main        --> catalogclient
    main        --> config
    http_h      --> service
    http_h      --> port
    http_h      --> observability
    http_h      --> swaggerdocs
    http_h      --> api
    consumer    --> service
    consumer    --> port
    service     --> port
    service     --> domain
    service     --> observability
    postgres    --> port
    postgres    --> domain
    valkey      --> port
    valkey      --> domain
    catalogclient --> port
    catalogclient --> domain
    port        --> domain
    unit        -.->|"imports"| service
    unit        -.->|"imports"| domain
    rls         -.->|"imports"| postgres
    integration -.->|"imports"| http_h
    e2e         -.->|"imports"| http_h
```

> Source: [`docs/architecture/mermaid/layer-model.mmd`](docs/architecture/mermaid/layer-model.mmd)

**Dependency rule:** `domain` ← `port` ← `service` ← `adapter` ← `cmd`. Nothing in `internal/core/` may import `internal/adapter/`. Enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`; `make arch-lint`, also part of `make ci`, runs it via `.github/scripts/arch-lint.sh`).

There is deliberately no `port.EventPublisher` and no event `outbox` package — this service never publishes an event, so there is nothing for such a port to do. The one outbox it has is platform-audit's `pending_audit_entries`, which carries Audit Log (AL-5) entries only and is delivered over HTTP by `auditoutbox.Runner` (see [Audit Log entries](#audit-log-entries-platform-audit-outbox)).

## Package dependency graph

```mermaid
graph LR
    main(["cmd/group-mapping/main.go"])

    http_h(["adapter/inbound/http"])
    consumer(["adapter/inbound/consumer"])

    postgres(["adapter/outbound/postgres"])
    valkey(["adapter/outbound/valkey"])
    catalogclient(["adapter/outbound/catalogclient"])

    gm_svc(["core/service — GroupMappingService"])
    off_svc(["core/service — OffboardingService"])

    port(["core/port"])
    domain(["core/domain"])
    observability(["internal/observability"])

    main        --> http_h
    main        --> consumer
    main        --> postgres
    main        --> valkey
    main        --> catalogclient
    main        --> gm_svc
    main        --> off_svc

    http_h      --> gm_svc
    http_h      --> port
    http_h      --> observability

    consumer    --> off_svc
    consumer    --> port

    gm_svc      --> port
    gm_svc      --> domain
    gm_svc      --> observability

    off_svc     --> port
    off_svc     --> domain
    off_svc     --> observability

    postgres    --> port
    postgres    --> domain

    valkey      --> port
    valkey      --> domain

    catalogclient --> port
    catalogclient --> domain

    port        --> domain
```

> Source: [`docs/architecture/mermaid/package-dependencies.mmd`](docs/architecture/mermaid/package-dependencies.mmd)

## Request flow

```mermaid
sequenceDiagram
    participant Client
    participant GW as API Gateway
    participant MW as gincommon middlewares
    participant RBAC as RequireRoles
    participant H as Gin Handler
    participant SVC as core/service
    participant DB as PostgreSQL (RLS)

    Client ->>+ GW: HTTP request (JWT already validated upstream)
    GW ->>+ MW: inject X-Tenant-Id / X-User-Id / X-Tenant-Roles headers
    Note over MW: maxBodySize (1 MiB cap, POST/PUT/PATCH) — oversized bodies → 400<br/>HandleMethodNotAllowed=true — wrong verb on known path → 405
    Note over MW: gincommon.ObservabilityMiddlewares — panic recovery, request-id,<br/>OTel HTTP server span (extracts incoming traceparent), correlation<br/>response headers, platform_http_requests_total / _duration_seconds,<br/>structured http_request log

    alt tenant-admin config endpoint (GM-1..GM-6)
        MW ->>+ RBAC: c.Next()
        Note over RBAC: gincommon.ProtectedMiddlewares parses X-Tenant-Id/X-User-Id/X-Tenant-Roles<br/>into RequestContext, then requireRoles: 403 unless tenant_admin/tenant_owner,<br/>then requireOwnTenant: 403 unless rc.TenantID == :id (GM-D9)
        RBAC ->>+ H: c.Next()
    else internal JIT resolution (GM-I1) — INTERNAL_HTTP_PORT only
        MW ->>+ H: c.Next()
        Note over H: separate Gin engine (Router.InternalHandler) on its own listener,<br/>HTTP_PORT does not route /internal/*. No RBAC, no ProtectedMiddlewares —<br/>mTLS-only network path, tenant isolation still enforced by RLS alone
    end

    Note over H: path param :id parsed as tenant UUID (uuid.Parse)<br/>request body bound + domain-level Validate() called

    alt validation fails
        H -->> Client: 400/422 RFC 9457 Problem Details (application/problem+json)
    else validation passes
        H ->>+ SVC: GetDeptRoleMappings / ReplaceDeptMappings / ResolveGroups / ...
        SVC ->>+ DB: postgres.withTenantTx(ctx, pool, tenantID, fn) — pgcommon.WithGUCSet + RunInTxWithRetryOpts
        Note over DB: SELECT set_config('app.tenant_id', $1, true) binds the GUC<br/>for this transaction only, then the query runs.<br/>RLS enforces isolation even if application code forgot a WHERE clause.
        DB -->>- SVC: rows (tenant-scoped) or DomainError
        SVC -->>- H: result or error
    end

    H -->>- MW: response (200/201/4xx/5xx, or 499 CLIENT_CLOSED_REQUEST if the client canceled)
    MW -->>- GW: return
    Note over MW: platform_http_requests_total / _duration_seconds recorded (gincommon)<br/>OTel span ended · structured http_request log written
    GW -->>- Client: HTTP response

    Note over Client,DB: GM-1/GM-3/GM-6 GET endpoints are cache-aside via gm:mappings:{tenant}:local (see cache-strategy.mmd).<br/>PUT endpoints follow the reconcile write flow (see reconcile-write-flow.mmd).<br/>GM-I1 resolution always reads straight through to Postgres — never cached (GM-D3, see cache-strategy.mmd).
```

> Source: [`docs/architecture/mermaid/request-flow.mmd`](docs/architecture/mermaid/request-flow.mmd)

## Reconcile write flow

Every `PUT` (GM-2, GM-4, GM-5) treats the request body as the **complete desired state** for that tenant and mapping type — not a delta. `internal/core/domain/reconcile.go`'s `Reconcile[T any](current, desired []T, key func(T) string)` computes the minimal `{toInsert, toDelete}` set by natural key; rows present in both are left untouched (no spurious `UPDATE`s, no `updated_at` churn on unchanged rows).

```mermaid
sequenceDiagram
    participant H as Handler
    participant SVC as GroupMappingService
    participant Catalog as CatalogClient
    participant Cat as Valkey (gm:departments)
    participant Repo as Repository
    participant TX as withTenantTx (postgres adapter, over pgcommon)
    participant DB as PostgreSQL
    participant Cache as Valkey (gm:mappings)

    H ->>+ SVC: ReplaceDeptRoleMappings / ReplaceTenantRoleMappings / ReplaceDeptMappings(ctx, tenantID, desired)

    Note over SVC: domain-level Validate() on every desired row first<br/>(e.g. role != "member" -> ErrInvalidRole, no I/O yet)

    opt GM-4 department mappings only
        SVC ->>+ Catalog: ValidateDepartments(ctx, departmentIDs)
        Catalog ->>+ Cat: GET gm:departments
        alt cache hit
            Cat -->> Catalog: department list (600s TTL)
        else cache miss
            Catalog ->> Catalog: fetch from Catalog Service over HTTP
            Catalog ->>+ Cat: SET gm:departments (600s TTL)
        end
        Catalog -->>- SVC: invalid department ids, or ErrCatalogUnavailable
        alt any department id not active in catalog
            SVC -->> H: ErrDepartmentNotInCatalog (422)
        end
    end

    SVC ->> SVC: withWriteAudit — port.WithAuditRecord(ctx, config.group_mapping.*.changed,<br/>actor x-user-id, group_names + mapping_count)
    SVC ->>+ Repo: ReplaceMappings(auditCtx, tenantID, desired)
    Repo ->>+ TX: withTenantTx(ctx, pool, tenantID, fn)
    TX ->>+ DB: SELECT set_config('app.tenant_id', $1, true)
    TX ->>+ DB: set_config('statement_timeout', …, true), set_config('lock_timeout', …, true)
    TX ->>+ DB: SELECT pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))
    Note over DB: per-tenant, per-table lock held until COMMIT/ROLLBACK — two concurrent<br/>PUTs (even a tenant's first, with no rows to lock) serialize instead of<br/>racing. A waiter past PG_LOCK_TIMEOUT fails 55P03 → 409 MAPPING_CONFLICT<br/>(only this lock's 55P03 — any other lock wait is 503 DB_UNAVAILABLE)
    TX ->>+ DB: SELECT ... WHERE tenant_id=$1 (read after the lock)
    DB -->>- TX: current rows

    TX ->> TX: domain.Reconcile[T](current, desired, key)
    Note over TX: generic set diff keyed by the row's natural key.<br/>toInsert = in desired, not in current (by key)<br/>toDelete = in current, not in desired (by key)<br/>rows present in both are left untouched — no spurious UPDATEs

    TX ->>+ DB: DELETE ... WHERE id = ANY(toDelete ids)
    TX ->>+ DB: UPDATE ... FROM unnest(...) (one statement: retained rows whose spelling/role_code changed)
    TX ->>+ DB: INSERT INTO ... SELECT FROM unnest(...) (one statement for all of toInsert)
    TX ->>+ DB: Auditor.record — INSERT INTO pending_audit_entries (platform-audit Enqueuer)<br/>the AuditRecord the service put on ctx; key = (entry_type, tenant, reconcile id minted here)
    TX ->>+ DB: SELECT ... WHERE tenant_id=$1 (reselect final state)
    Note over DB: delete+insert+audit entry+reselect commit or roll back together<br/>(one audit entry per committed PUT, even an empty diff; none on rollback).<br/>Re-submitting the same desired set twice is a no-op the second<br/>time (toInsert/toDelete both empty) — PUT is idempotent.
    DB -->>- TX: final rows
    TX -->>- Repo: nil
    Repo -->>- SVC: updated mapping set

    SVC ->>+ Cache: InvalidateMappings(WithoutCancel(ctx) + 1s timeout, tenantID), one retry
    Note over Cache: SET gm:mappings:{tenant}:local = __invalidated__ (15s fence) — detached from<br/>the request's cancellation (the write already committed). Still best-effort:<br/>a final failure is logged + counted (iam_group_mapping_cache_invalidation_failures_total)<br/>and the next GM-1/GM-3/GM-6 read may serve a stale snapshot until the 120s TTL<br/>(GM-I1 is unaffected either way — it never reads this key)
    Cache -->>- SVC: ok (or logged, non-fatal)

    SVC ->> SVC: metrics.RecordWrite(ctx, mappingType, "success"|"rejected"|"canceled"|"error")
    SVC -->>- H: updated mapping set
```

> Source: [`docs/architecture/mermaid/reconcile-write-flow.mmd`](docs/architecture/mermaid/reconcile-write-flow.mmd)

The natural key per table, enforced case-insensitively by the unique `uq_*_group_key*` indexes in `internal/adapter/outbound/postgres/migrations/0001_init.up.sql`. `group_key` is a stored column computed in Go by `domain.GroupKey` (NFC + Unicode case folding, `golang.org/x/text/cases`) — the single case-folding authority for DTO duplicate checks, reconcile keys, uniqueness, and lookups (`group_key = ANY($2)`); Postgres `lower()`, whose result depends on the database's `LC_CTYPE`, is never used:

| Table | Natural key |
|---|---|
| `group_dept_role_mappings` | `(tenant_id, group_key)` — one role per group, no department component |
| `group_tenant_role_mappings` | `(tenant_id, group_key)` — one role per group |
| `group_dept_mappings` | `(tenant_id, group_key, department_id)` — a group may map to multiple departments |

## Event consumer flow

This service is **receive-only** on the event bus: it consumes exactly two event types (`TenantMembershipsPurged` and `DepartmentCatalogChanged`) and publishes zero. There is no event outbox, no SNS/EventBridge producer, and no Glue schema registration anywhere in this codebase. The one Glue-aware piece is inbound: Core publishes `TenantMembershipsPurged` through its Glue codec when its registry is configured, and platform-events decodes `data` before `Handle` whenever `dataschema` is set, so both consumers carry a registry-free `GlueDecodeCodec` (platform-events `pkg/events/glue.go`) that strips the 18-byte header. The consumer's options live in `internal/adapter/inbound/consumer/options.go` (`Options(Settings{Concurrency, VisibilityTimeout, HandlerTimeout, DrainTimeout, DLQ}, logger, metrics)`): `WithConcurrency`, `WithMaxReceiveCount(4)` + `DeadLetterHandler`, so the dead-letter handler runs on the 5th and last delivery, `events.WithDLQForwarding(dlq)` and `WithConsumerCodec(events.GlueDecodeCodec{})`. With forwarding, platform-events itself forwards the original message (raw body and attributes) to the DLQ in two cases, deleting the source only once the forward succeeds: a body that is not a valid envelope (`DLQReason` `malformed message body: ...` — it is no longer deleted and lost), and that 5th delivery once `DeadLetterHandler` has logged it, counted `iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}` and returned nil. SQS's own redrive remains the backstop if a forward fails. `SQS_VISIBILITY_TIMEOUT` (60s, the queue's own; visibility is extended while a message is processed), `SQS_HANDLER_TIMEOUT` (30s) and `SQS_DRAIN_TIMEOUT` (35s) set the consumer's timeouts.

The handler is `OffboardingConsumer.Pipeline(ctx, PipelineConfig{Ledger, Validator, DLQ, QueueURL})` (`pipeline.go`). From the outside in, its layers are:

1. **DLQ routing** (`dlq.go`, `routeRejectsToDLQ`).
2. **Envelope and consumed-schema checks.** `rejectMalformed` refuses an empty type or a non-UUID id. `validateConsumed` checks `data` against the JSON Schema embedded from `api/asyncapi.yaml` by `make extract-schemas`. It makes no Glue call, and an event type with no schema passes through.
3. **The platform-events inbox** (`WithDedup` → `inbox.Handler`): a recorded `id` is acknowledged without running `Handle` and counted in `platform_duplicate_messages_total`; an `id` is recorded only after `Handle` returns nil.
4. **`Handle`.**

The Tier 1 `platform_messages_*` metrics are platform-events' own, recorded by its SQS consumer around this handler; the pipeline adds no metrics layer.

A **permanent reject** is an error that fails the same way on every redelivery: `schema_violation`, `malformed_envelope`, `payload_mismatch` or `stale_purge` (`dlqReason`). The router forwards it through platform-events' `DLQPublisher` to the DLQ in the queue's own `RedrivePolicy`, on the message's **first** delivery, counted in `iam_group_mapping_dead_lettered_messages_total{reason}` (platform-events records it as `platform_dlq_messages_total{reason="explicit"}`). It forwards the **original** SQS message (`events.SourceMessageFromContext`: the raw body, Glue framing and `dataschema` included, plus the original attributes such as `traceparent`) with the `DLQReason`; only if the original is unavailable or the DLQ rejects it as `ErrDLQInvalidMessage` does it fall back to the decoded envelope with `dataschema` cleared. The source message is then acknowledged. Anything else is retried until the 5th delivery, as above. At startup `checkDLQ` resolves the DLQ: a missing or malformed RedrivePolicy (`ErrDLQNotConfigured` / `ErrDLQInvalidRedrivePolicy`) fails startup (`build consumer pipeline`), while a transient lookup error is logged and routing stays on (`SendToDLQ` resolves it again lazily). If a forward fails, the original error is returned and the reject falls back to normal retry and redrive.

```mermaid
sequenceDiagram
    participant SQS as tenant-lifecycle-groupmap-q
    participant PE as platform-events SQS consumer<br/>(consumer.Options)
    participant P as consumer.Pipeline<br/>(DLQ router → checks)
    participant Idem as platform-events inbox<br/>(processed_events)
    participant C as OffboardingConsumer.Handle
    participant SVC as OffboardingService
    participant Repo as TenantPurgeRepository
    participant DB as PostgreSQL
    participant Cache as Valkey (gm:mappings)
    participant DLQ as tenant-lifecycle-groupmap-q-dlq
    participant DLQP as platform-events DLQPublisher

    Note over SQS,DLQ: This service is receive-only on the event bus.<br/>It consumes exactly two event types (TenantMembershipsPurged + DepartmentCatalogChanged) and publishes zero — no event outbox, no SNS producer<br/>(pending_audit_entries is the platform-audit audit outbox, delivered to Audit Log over HTTP).<br/>platform-events records platform_messages_* / platform_retry_total / platform_dlq_messages_total around the handler.

    SQS ->>+ PE: TenantMembershipsPurged{id, type, tenant_id, time, data}
    alt body is not a valid envelope
        PE ->> DLQ: WithDLQForwarding — forward the raw body + attributes (DLQReason "malformed message body: ..."), then delete the source
    end
    opt dataschema set (Core published through its Glue codec)
        PE ->> PE: GlueDecodeCodec.Decode — strip 18-byte header, no registry lookup<br/>(without WithConsumerCodec this decode fails and Handle never runs)
    end
    alt ApproximateReceiveCount > 4 (5th and last delivery)
        PE ->> PE: DeadLetterHandler — log "exhausted retries", count iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}, return nil
        PE ->> DLQ: WithDLQForwarding — forward the original body + attributes (DLQReason "receive count N exceeded..."), then delete the source
        Note over PE,DLQ: forward failed → the message stays and SQS's RedrivePolicy (maxReceiveCount=5) is the backstop
    end
    PE ->>+ P: Pipeline(env) — deliveries 1-4
    P ->> P: rejectMalformed — env.Type set, env.ID a UUID
    P ->> P: validateConsumed — data against the embedded schema for env.Type<br/>(schemas/*.json from api/asyncapi.yaml, no Glue call, unknown type passes through)
    P ->> Idem: IsProcessed(ctx, event_id) (inbox.Handler, via WithDedup)

    alt already processed (duplicate redelivery)
        Idem -->> SQS: nil (ack — no cascade re-run, platform_duplicate_messages_total +1)
    else not yet processed
        Idem ->> C: Handle(env)
        C ->> C: exact type match (unknown type → count, log, return nil)<br/>validate env.TenantID (uuid), data.tenant_id == env.tenant_id
        alt env.time older than 8 days (maxEventAge = processed_events retention)
            C -->> P: ErrStalePurge (zero time, or an id in STALE_PURGE_OVERRIDE_EVENT_IDS, accepted)
        end
        C ->>+ SVC: HandleTenantOffboarded(ctx, tenant_id, PurgeEvent{ID: event_id, OccurredAt: env.time})
        SVC ->> SVC: port.WithAuditRecord — config.group_mapping.purged, action delete,<br/>system actor, key parts ("purged", event_id), OccurredAt = env.time<br/>(zero → processing time + WARN)
        SVC ->>+ Repo: PurgeTenantMappings(ctx, tenant_id)
        Repo ->>+ DB: withTenantTx: per table (dept_role → tenant_role → dept),<br/>reconcile advisory lock, then DELETE WHERE tenant_id=$1
        Repo ->> DB: Auditor.record — INSERT pending_audit_entries<br/>(metadata event_id + per-table deleted counts)
        DB -->>- Repo: COMMIT — deletes and audit entry together
        Repo -->>- SVC: PurgeCounts
        Note over SVC,Repo: ONE transaction: the three deletes and the audit entry commit or roll back<br/>together, so a failure is retried in full on redelivery. A redelivery enqueues the<br/>same audit key with the same occurred_at: a no-op while pending, an idempotent replay<br/>at Audit Log after delivery.
        SVC ->>+ Cache: InvalidateMappings(ctx, tenant_id) — same fence as the write path
        Cache -->>- SVC: ok (best-effort)
        SVC ->> SVC: metrics.RecordOffboardingCascade(ctx, "success"|"error")
        SVC -->>- C: nil | error

        alt cascade succeeded
            C -->> Idem: nil
            Idem ->> Idem: MarkProcessed(ctx, event_id)<br/>ON CONFLICT DO NOTHING — safe if a concurrent<br/>redelivery already recorded the same event_id
            Idem -->> SQS: nil (ack — message deleted)
        else cascade failed
            C -->> Idem: error (not recorded)
            Idem -->> SQS: error (message stays on queue for redelivery)
            Note over SQS,DLQ: redelivered — Handle sees deliveries 1-4, DeadLetterHandler the 5th,<br/>then platform-events forwards it to the DLQ (14-day retention)
        end
    end
    alt permanent reject (schema_violation, malformed_envelope, payload_mismatch, stale_purge)
        P ->>+ DLQP: SendToDLQ(queue, ORIGINAL body + attributes, DLQReason)<br/>(decoded envelope, dataschema cleared, only if the original is unavailable or ErrDLQInvalidMessage)
        DLQP ->> DLQ: SendMessage (+ EventType, DLQReason, OriginalQueue, FailedAt, ConsumerName)
        DLQP -->>- P: ok
        P ->> P: count iam_group_mapping_dead_lettered_messages_total{reason}
        P -->> SQS: nil (ack — forwarded on the FIRST delivery, never retried)
        Note over P,DLQ: forward failed → the original error is returned: normal retry, then redrive.<br/>A missing or malformed RedrivePolicy fails startup instead (checkDLQ)
    end
    deactivate P
    deactivate PE
```

> Source: [`docs/architecture/mermaid/event-consumer-flow.mmd`](docs/architecture/mermaid/event-consumer-flow.mmd)

Idempotency is checked **before** doing any work and recorded **only after** the cascade fully succeeds — never the reverse. Marking an event processed before the cascade completes would risk silently skipping a tenant's mappings forever if the process crashed in between.

A `TenantMembershipsPurged` whose envelope `time` is older than 8 days (`maxEventAge`, equal to the `processed_events` retention) is refused with `ErrStalePurge`, a permanent reject forwarded to the DLQ, rather than replayed: past that window the dedup record may already be pruned, and a late redrive could wipe a tenant re-onboarded under the same id since. A zero timestamp is accepted.

### Schema dependency on the producer

This service registers and versions nothing in a schema registry. It publishes zero events, so it has no Glue client, no Glue permissions, and nothing to register. It does use `platform-schemagov` locally: `make extract-schemas` derives the JSON Schema of the consumed `TenantMembershipsPurgedPayload` (the envelope's `data`) from `api/asyncapi.yaml` into `internal/adapter/inbound/consumer/schemas/`, and `make schema-validate` runs schema-gov's checks and fails on extract drift. That schema must match the producer's own (`iam-org-membership` `tenant_memberships_purged.json`, identical today: `tenant_id` required, `actor_id` optional, open). A stricter one would reject real purges. The envelope itself is documented in `components/schemas/PlatformEventsEnvelope`, and `x-consumer-schema-dependency` lists the envelope fields this consumer reads.

We have no automated visibility into the producer's own schema lifecycle. If the producer ever deprecates `TenantMembershipsPurged` in favor of a replacement event type, this service needs a **new consumer** for that replacement, added ahead of the producer's retirement deadline — nothing here will fail CI or page anyone automatically when that happens. Treat any deprecation notice from the producer team as a ticket the moment it's announced.

### Single source of truth, embedded once

`api/asyncapi.yaml` is hand-maintained and embedded into the compiled binary exactly once, by `api/embed.go` (`//go:embed asyncapi.yaml` → `api.AsyncAPISpec`) — mirroring `iam-tender-acl`'s own `api/embed.go` pattern. There is no second, hand-synced copy under `internal/adapter/inbound/http/` (an earlier revision of this service kept one, refreshed via a `make docs-sync` target that has since been removed): `handler_docs.go`'s raw-spec handler and `asyncapi_catalog.go`'s rendered-catalog handler both import and read `api.AsyncAPISpec` directly, so editing `api/asyncapi.yaml` and rebuilding is the entire workflow.

`api/asyncapi.yaml` also declares two reusable `components.tags` — `consumed` (carried by the `TenantMembershipsPurged` message and the `receiveTenantMembershipsPurged` operation) and `published` (carried by nothing today, GM-EVT-1 — declared anyway, for symmetry with every sibling service's spec, exactly matching `iam-tender-acl`'s own stated rationale for the same empty tag). The `GET /asyncapi` catalog viewer (`asyncapi_catalog.go`) reads these tags to render "Published Messages" and "Consumed Messages" as two independent sidebar groups and page sections, each omitted when empty — so "Published Messages" does not appear today, and messages/schemas are walked directly off the parsed spec rather than a hand-maintained name list, so a future addition to `api/asyncapi.yaml` renders without a matching code change here.

## Audit Log entries (platform-audit outbox)

GM-2, GM-4, GM-5 and the `TenantMembershipsPurged` cascade each record one Audit Log (AL-5) entry through `platform-audit` v0.1.0 in **outbox mode** (platform-audit `docs/guides/iam-adopters.md` §5.4, library LLD §18.4). The entry is written into the library-owned `pending_audit_entries` table **inside the write's own `withTenantTx` transaction**, so it exists if and only if the write commits; an in-process `auditoutbox.Runner` delivers it to iam-audit-log afterwards, with retries. An Audit Log outage only grows the backlog — it never fails, slows or rolls back a write.

- **Hand-off.** The service builds a `port.AuditRecord` (`internal/core/port/audit.go`) and attaches it to the context (`port.WithAuditRecord`); `withWriteAudit` does it for GM-2/GM-4/GM-5 and `OffboardingService.HandleTenantOffboarded` for the purge. The repository's `postgres.Auditor` (`internal/adapter/outbound/postgres/audit.go`, over one `auditoutbox.Enqueuer`) enqueues it after the diff is applied (and before the reselect). The core never imports the library.
- **GM-2/GM-4/GM-5:** entry types `config.group_mapping.department_roles.changed`, `config.group_mapping.departments.changed`, `config.group_mapping.tenant_roles.changed`; action `update`, `source_event_type` `GroupMappingChanged`; actor `user` with the `x-user-id` IdP subject; target `{type: tenant, id}`. Metadata: `group_names` (the desired set's distinct names, in request order) and `mapping_count`. If the metadata exceeds `AUDIT_MAX_METADATA_BYTES` (8 KiB), `group_names` is cut to the longest prefix that fits and `group_names_truncated: true` is added; `mapping_count` keeps the full count. One entry per committed PUT, including a PUT whose diff was empty. Key: `Enqueuer.NewKeyStrict(entry_type, tenant_id, reconcile_id)`, where `reconcile_id` is a UUID minted inside the transaction (a `40001`/`40P01` retry rolls the earlier attempt's row back, so each committed reconcile has exactly one key); `occurred_at` is also taken inside the transaction.
- **Purge cascade:** `postgres.TenantPurgeRepository` (`port.TenantMappingsPurger`) takes each table's reconcile lock (same order every time), deletes the tenant's rows from all three mapping tables and enqueues `config.group_mapping.purged` in **one** transaction. Action `delete`, `source_event_type` `GroupMappingsPurged`, actor the IAM system actor (`iam_system`, `…00a1`), target `{type: tenant, id}`, metadata `event_id` and `dept_role_deleted`/`tenant_role_deleted`/`dept_deleted`. Key `NewKeyStrict("purged", event_id)`; `occurred_at` is the envelope's `time` (`port.PurgeEvent`), or the processing time with a WARN when the envelope has none. A redelivery enqueues the same key and time: a no-op while the first entry is pending, an idempotent replay at Audit Log once delivered. The type is producer-restricted to `iam-group-mapping`, so `AUDIT_SOURCE_SERVICE` must stay `iam-group-mapping` (startup refuses any other value).
- **Invalid entries never fail a write.** An entry the library rejects (e.g. an empty or non-UUID `x-user-id` actor — never attributed to the system actor, which only the purge sets via `AuditRecord.SystemActor`) is logged, counted in `platform_audit_invalid_entries_total{reason}` and skipped; the write still commits. Only a database error on the transaction is returned.
- **Delivery.** `buildAudit` (`cmd/group-mapping/main.go`) runs `auditoutbox.CheckEnqueueAccess` on the app pool (startup fails if `group_mapping_app` cannot `INSERT` — `Enqueue` would otherwise swallow the permission error and lose every entry), builds the Enqueuer and `postgres.Auditor`, and starts the Runner on a separate pgcommon pool (`audit_drainer`, `MaxConns` 2, no tenant GUC) from `AUDIT_DRAINER_DATABASE_URL`, as the `NOBYPASSRLS` role `group_mapping_audit_drainer`; right after that pool opens, `postgres.VerifyDrainerRuntime` refuses an unsafe drainer role (`ErrUnsafeDrainerRole`: SUPERUSER/BYPASSRLS, a member of `group_mapping_app` or of such a role, owner of `pending_audit_entries`, or holding a privilege on a mapping table or `processed_events`), and `NewRunner` then verifies the role sees every tenant's rows. Unset URL: no runner, a WARN, entries queue (refused in production). Empty `AUDIT_LOG_BASE_URL`: the runner runs with delivery disabled. The Runner is started in the errgroup, is in `/healthz` (liveness, `Runner.Alive`), never `/readyz`, and is stopped in parallel with the SQS consumer (`auditStopTimeout` 10s).
- **Not an event outbox.** `pending_audit_entries` is delivered to Audit Log over HTTP and publishes nothing to the event bus; this service still publishes zero events.

## Cache strategy

```mermaid
flowchart TD
    subgraph keys["Cache Key Namespace  (Valkey)"]
        k1["gm:departments\n→ []DepartmentValidity from the Catalog Service\nTTL: 600s, no jitter — global, not tenant-scoped"]
        k2["gm:mappings:{tenant}:local\n→ full GroupResolution snapshot\n(dept-role + tenant-role + dept mappings)\nTTL: 120s, no jitter"]
    end

    subgraph adminreads["GM-1 / GM-3 / GM-6 — Tenant-Admin Reads  (GET .../department-roles, .../departments, .../tenant-roles)"]
        A1(["RBAC-checked caller"]) --> A2{"gm:mappings:{tenant}:local\ncache hit?"}
        A2 -- "yes (fence = miss)" --> A3["metrics.RecordCacheHit(true)\nextract this table's slice from the snapshot\nReturn 200 immediately"]
        A2 -- no  --> A4["metrics.RecordCacheHit(false)\nload full snapshot: 3 repos in parallel\n(dept-role, tenant-role, dept), RLS-scoped"]
        A4 --> A5["SetMappings — back-fill cache, 120s TTL\nSET NX: never overwrites an invalidation fence"]
        A5 --> A6["extract this table's slice from the snapshot\nReturn 200"]
    end

    subgraph resolve["GM-I1 — Internal JIT Resolution  (POST /internal/tenants/:id/group-resolution)"]
        R1(["mTLS-only caller, no RBAC\n(INTERNAL_HTTP_PORT)"]) --> R2["normalize names (trim/NFC, dedup by GroupKey)\nempty → return [] with no DB call"]
        R2 --> R3["GroupResolver: 3 SQL-filtered lookups in ONE\nwithTenantTx on one connection:\ngroup_key = ANY($2), RLS-scoped\n— gm:mappings:{tenant}:local is never read or written here\nReturn 200"]
    end

    subgraph catalog["GM-4 — Department Validation  (PUT .../departments)"]
        C1(["ReplaceDeptMappings"]) --> C2{"gm:departments\ncache hit?"}
        C2 -- yes --> C3["Validate desired department ids against\ncached department list"]
        C2 -- no  --> C4["Fetch from Catalog Service over HTTP"]
        C4 --> C5["SetDepartments — back-fill cache, 600s TTL\n(singleflight-collapsed, 8 MiB body cap)"]
        C5 --> C3
        C3 --> C6{"any department id not active?"}
        C6 -- "yes, list was cached" --> C9["refetch once from Catalog Service\n(refetch failure → cached verdict stands)"]
        C9 --> C6b{"still rejected?"}
        C6b -- yes --> C7
        C6b -- no --> C8
        C6 -- "yes, list was fresh" --> C7["ErrDepartmentNotInCatalog, 422\nno write attempted"]
        C6 -- no  --> C8["Proceed to reconcile write"]
    end

    subgraph write["Write / Invalidation Path  (any PUT — GM-2, GM-4, GM-5)"]
        W1(["Reconcile + commit inside\na single withTenantTx"]) --> W2{"Committed?"}
        W2 -- no → rollback --> W3["No cache operation\ntransaction error returned"]
        W2 -- yes --> W4["InvalidateMappings(tenantID)\nSET gm:mappings:{tenant}:local = __invalidated__, 15s TTL\n(detached ctx, 1s/attempt, one retry — final failure\nlogged + counted, not fatal)"]
        W4 --> W5["Return updated mapping set\nReads within 15s go to Postgres uncached; after the fence\nexpires the next GM-1/GM-3/GM-6 read re-populates\n— GM-I1 is unaffected, it never used it"]
    end

    subgraph offboard["Tenant Offboarding Cascade"]
        O1(["TenantMembershipsPurged consumed"]) --> O2["DELETE from all 3 tables"]
        O2 --> O3["InvalidateMappings(tenantID)\nsame fence as the write path"]
    end

    subgraph ttl["TTL Self-Healing"]
        T1["Valkey unavailable, or a fence/SET write fails"] --> T2["Stale/absent entry\nat worst serves data up to 120s or 600s old"]
        T2 --> T3["Next read past TTL re-populates\nfrom the source of truth"]
    end

    note1["gm:departments is never invalidated by a write in this service —\nit expires on its own 600s TTL and is refreshed lazily on the next miss.\nOnly gm:mappings:{tenant}:local is explicitly invalidated (fenced), because it is the\nonly region this service's own writes can make stale."]

    note2["GM-D3: GM-I1 deliberately never touches gm:mappings:{tenant}:local.\nIt sits on the login/provisioning hot path, where a stale cache is a\ncorrectness risk, not just a latency one — so it always reads live."]
```

> Source: [`docs/architecture/mermaid/cache-strategy.mmd`](docs/architecture/mermaid/cache-strategy.mmd)

Valkey is advisory everywhere: every read path falls back to Postgres on a cache miss or a Valkey outage, and `/readyz` never fails on Valkey or the Catalog Service — it reports them `"degraded"` (results cached 30s) and gates only on Postgres (see `handler_health.go`). Invalidation writes a 15s `__invalidated__` fence rather than a `DEL`, and back-fill is `SET NX`, so a reader holding a pre-write snapshot can't repopulate stale data over it; reads within those 15s go to Postgres. The write path's invalidation runs on `context.WithoutCancel` (1s per attempt, one retry), so a client disconnecting after commit no longer skips the fence; a final failure increments `iam_group_mapping_cache_invalidation_failures_total`.

## Data model overview

Database `group_mapping` on shared RDS PostgreSQL (PgBouncer-fronted, transaction pooling). **Five tables**: the three mapping tables, defined in `internal/adapter/outbound/postgres/migrations/0001_init.up.sql` with case-insensitive natural keys (on the Go-computed `group_key` column); `processed_events`, whose schema platform-events' inbox owns (`inbox.ApplySchema`, applied by `RunMigrations` before `0001_init`, which only grants on it); and `pending_audit_entries`, platform-audit's outbox, whose schema the library owns (`auditoutbox.ApplySchema`, tracked in `platform_audit_schema_migrations`, applied after the inbox schema and before this service's migrations) and to which `0002_audit_outbox` adds RLS, grants and the drainer role:

| Table | Natural key | RLS | Notes |
|---|---|---|---|
| `group_dept_role_mappings` | `(tenant_id, group_key)` | `ENABLE`+`FORCE`, `REVOKE ALL FROM PUBLIC` | `role_code dept_role` (enum: `preparator`, `reviewer`, `approver`) |
| `group_tenant_role_mappings` | `(tenant_id, group_key)` | `ENABLE`+`FORCE`, `REVOKE ALL FROM PUBLIC` | `role_id uuid NOT NULL` (see migration 0003) — resolved at write time against `gm:roles` cache (Catalog roles feed, ADR-0009); `member`-equivalent rejection is enforced at the application layer |
| `group_dept_mappings` | `(tenant_id, group_key, department_id)` | `ENABLE`+`FORCE`, `REVOKE ALL FROM PUBLIC` | `department_id` validated against the Catalog Service (`gm:departments` cache), not a local FK — there is no local `departments` table to reference |
| `processed_events` | `(event_id, consumer)` | none (RLS-exempt, not tenant-scoped) | Global idempotency ledger (platform-events `inbox.Store`, `consumer = offboarding_consumer`); 8-day retention, pruned by `inbox.Store.Prune` at startup (after ≤1m jitter) and then hourly (`runProcessedEventsCleanup`, `cmd/group-mapping/main.go`) |
| `pending_audit_entries` | library-owned (platform-audit `auditoutbox.ApplySchema`) | `ENABLE`+`FORCE`, `REVOKE ALL FROM PUBLIC`, `tenant_isolation` + `audit_drainer_all` (`0002_audit_outbox`) | Audit Log (AL-5) outbox: GM-2/GM-4/GM-5 and the purge cascade enqueue one row in their own transaction; `auditoutbox.Runner` delivers and removes it as `group_mapping_audit_drainer`. Audit-only — not an event outbox |

Every mapping table carries `id`, `tenant_id`, `keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> '')`, `group_key text NOT NULL CHECK (group_key <> '')`, `created_at`, `updated_at`, and `record_version bigint NOT NULL DEFAULT 1 CHECK (record_version > 0)`, bumped by the shared `touch_row()` `BEFORE UPDATE ... FOR EACH ROW` trigger, guarded by `WHEN (OLD.* IS DISTINCT FROM NEW.*)` so a no-op reconcile write never spuriously advances the version (see [Reconcile write flow](#reconcile-write-flow) and [Concurrency](#concurrency)).

**Three Postgres roles** — none of the runtime ones `BYPASSRLS`; this service has no equivalent of the `NOLOGIN BYPASSRLS` compliance-read role some sibling services use:

| Role | Grants | Used by |
|---|---|---|
| `group_mapping_app` | `SELECT, INSERT, UPDATE, DELETE` on the three mapping tables and `processed_events`, `SELECT, INSERT` on `pending_audit_entries` (`0002_audit_outbox`), `NOSUPERUSER NOBYPASSRLS` — created by the migration itself if absent, `NOLOGIN` with **no password**; the login password is provisioned out of band (`ALTER ROLE group_mapping_app LOGIN PASSWORD ...`; docker-compose does it via `deploy/local/postgres-init/01-app-role.sql`, the testcontainers fixture via `ALTER ROLE`). The migration `RAISE`s if an existing role is `SUPERUSER` or `BYPASSRLS`, and the down migration never drops it | The running server pod's `pgcommon.Pool` (`DATABASE_URL`) |
| `group_mapping_audit_drainer` | `SELECT, INSERT, UPDATE, DELETE` on `pending_audit_entries` only (no mapping table), `USAGE` on schema `public`, `NOSUPERUSER NOBYPASSRLS`; cross-tenant only through its `audit_drainer_all` policy. Created `NOLOGIN` by `0002_audit_outbox` if absent (the migration refuses a drainer that is, or is a member of, a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction); `VerifyDrainerRuntime` re-checks it at startup; login password provisioned out of band like `group_mapping_app`'s (docker-compose: `deploy/local/postgres-init/02-audit-drainer-role.sql`) | platform-audit's `auditoutbox.Runner`, on its own `audit_drainer` pool (`AUDIT_DRAINER_DATABASE_URL`) |
| *(externally-provisioned migration role)* | `BYPASSRLS`, DDL | `postgres.RunMigrations` (`MIGRATION_DATABASE_URL`) — deliberately **not** created by this migration itself, to avoid the chicken-and-egg problem of a migration creating the very role required to run it (unlike `group_mapping_app`, which the migration *is* privileged enough to create, since it needs no elevated grant) |

The migration also runs `REVOKE CREATE ON SCHEMA public FROM PUBLIC` — the app role needs no DDL at all.

Full table/enum/constraint catalogue is in [`.claude/database.md`](.claude/database.md).

## Row-Level Security (RLS) and GUC injection

```mermaid
sequenceDiagram
    participant Caller as Service method
    participant TX as withTenantTx (postgres adapter)
    participant Pool as pgx Pool (platform-pgcommon)
    participant DB as PostgreSQL (RLS)

    Note over Caller,TX: Every tenant-scoped repository call goes through withTenantTx —<br/>there is no code path that hands out a bare connection/tx.

    Caller ->>+ TX: withTenantTx(ctx, pool, tenantID, fn)
    TX ->>+ Pool: Begin(ctx)
    Pool ->>+ DB: BEGIN
    DB -->>- Pool: tx started

    TX ->>+ DB: SELECT set_config('app.tenant_id', $1, true)
    Note over DB: third argument true = "is_local" — the GUC is bound for the<br/>lifetime of THIS transaction only. It is unset automatically at<br/>COMMIT/ROLLBACK, so a pooled connection (PgBouncer transaction<br/>mode) can never leak one tenant's GUC into the next tenant's<br/>transaction on the same physical connection.
    DB -->>- TX: ok

    TX ->>+ DB: fn(ctx, tx) — the actual SELECT/INSERT/UPDATE/DELETE
    Note over DB: RLS POLICY USING/WITH CHECK<br/>(tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)<br/>enforces tenant isolation at the DB layer — no cross-tenant<br/>leakage is possible even if application code omits a<br/>WHERE tenant_id = ? clause.

    Note over DB: Fail-closed on a missing/never-bound GUC:<br/>current_setting(..., true) returns NULL the first time a session<br/>references app.tenant_id, but once ANY transaction on that<br/>connection has set it, Postgres registers a session-level<br/>placeholder that reverts to '' (empty string, not NULL) after<br/>COMMIT — the exact pattern PgBouncer's connection reuse produces.<br/>NULLIF(...,'') normalizes both cases to NULL before the ::uuid<br/>cast, so "tenant_id = NULL" is never true — every row excluded on<br/>read, every write rejected — instead of an "invalid input syntax<br/>for type uuid" error on the bare '' value.

    DB -->>- TX: rows / rows affected
    TX ->>+ DB: COMMIT (or ROLLBACK if fn returned an error)
    DB -->>- TX: done
    TX -->>- Caller: result, error

    Note over Caller,DB: This exact bug — the '' vs NULL revert — was caught by<br/>TestRLS_NoGUCLeakageAcrossPooledConnection actually running<br/>two transactions back-to-back on one pooled connection, the<br/>second with no GUC bound at all.
```

> Source: [`docs/architecture/mermaid/rls-guc-flow.mmd`](docs/architecture/mermaid/rls-guc-flow.mmd)

All three mapping tables have both `ENABLE ROW LEVEL SECURITY` and `FORCE ROW LEVEL SECURITY` (`internal/adapter/outbound/postgres/migrations/0001_init.up.sql`). `FORCE` matters: without it, RLS is bypassed for the table owner, which would silently defeat the policy for any migration or admin tooling that connects as the owning role. The runtime role, `group_mapping_app`, is created `NOBYPASSRLS` in the same migration — and the migration refuses to proceed against a pre-existing role that is `SUPERUSER` or `BYPASSRLS` — so it can never bypass RLS even by accident, and no future migration may widen that grant. `PG_BOUNCER_MODE=false` is rejected at startup, so the tenant GUC is always bound transaction-locally.

`pending_audit_entries` (platform-audit's outbox) is `ENABLE`d + `FORCE`d by `0002_audit_outbox.up.sql`, with `REVOKE ALL FROM PUBLIC` and the same `tenant_isolation` expression as the mapping tables: GM-2/GM-4/GM-5 and the purge cascade enqueue inside `withTenantTx`, under the write's own tenant GUC (`group_mapping_app` has `SELECT, INSERT` only). The runner's role `group_mapping_audit_drainer` is `NOBYPASSRLS` too and sees every tenant's rows only through its own `audit_drainer_all` policy (`FOR ALL TO group_mapping_audit_drainer USING (true)`); it has `SELECT, INSERT, UPDATE, DELETE` on this table and no grant on any mapping table. No `BYPASSRLS` credential runs in the pods.

`processed_events` (created by platform-events' `inbox.ApplySchema`; `0001_init.up.sql` only grants on it) intentionally carries **no** RLS policy — it is not tenant-scoped data, it is a global idempotency ledger keyed by `(event_id, consumer)`, so platform-events' `inbox.Store` queries it on the app-role pool with no tenant GUC rather than through `withTenantTx`.

## Observability stack

```mermaid
graph LR
    subgraph request["Per-request middleware chain (router.go)"]
        obs_mw["gincommon.ObservabilityMiddlewares\n· panic recovery — defer recover(), log panic + stack, 500 application/problem+json\n· request-id — read/generate X-Request-Id\n· OTel HTTP server span — extracts incoming traceparent\n· correlation response headers — X-Trace-Id / X-Request-Id\n· platform_http_* Prometheus metrics\n· structured http_request log\n· request timeout (Config.RequestTimeout, 15s)"]
        reqctx["gincommon.ProtectedMiddlewares (GM-1..GM-6 only)\n· parse X-Tenant-Id / X-User-Id / X-Tenant-Roles\n· store RequestContext in Gin context"]
    end

    subgraph prom["Prometheus metrics  →  GET /metrics (separate port, METRICS_PORT)"]
        p1["platform_http_requests_total\n{method, route, status_class, error_class}\n(gincommon)"]
        p2["platform_http_request_duration_seconds\n{method, route, status_class, error_class}\n(gincommon)"]
        p2b["platform_http_request_timeouts_total\n{method, route} — gincommon's Config.RequestTimeout (15s)\nfired with no handler answer (backstop only)"]
        ptier1["platform_messages_received/processed/failed_total,\nplatform_retry_total, platform_dlq_messages_total,\nplatform_duplicate_messages_total,\nplatform_queue_depth / platform_dlq_depth (proposed, graphed)\n{queue / operation, event_type, reason} — platform-events,\naround the offboarding consumer handler\n(every series carries domain, environment, service,\ninjected centrally — version only on platform_build_info)"]
        p3["iam_group_mapping_writes_total\n{mapping_type, result}\nmapping_type ∈ {dept_role, tenant_role, dept}"]
        p4["iam_group_mapping_resolution_calls_total\n{result}  — GM-I1 calls\n(client cancel → result=canceled, not error)"]
        p5["iam_group_mapping_tenant_offboarding_cascade_total\n{result}  — offboarding consumer"]
        p6["iam_group_mapping_cache_hit_ratio\ngauge — hits / (hits+misses) since process start,\nfed by RecordCacheHit on GM-1/3/6 + GM-4 lookups\n(not pre-initialized)"]
        p7["iam_group_mapping_cache_requests_total\n{key, result} — per-lookup counter\nthe cache-hit alert rates"]
        p8["iam_group_mapping_cache_invalidation_failures_total\npost-commit fence failed after its retry"]
        p9["iam_group_mapping_db_up\ngauge 1/0 — /readyz Postgres check (dbReadiness)"]
        p10["iam_group_mapping_unknown_event_acknowledged_total\n{consumer, event_type} — unwired event types acked"]
        p11["iam_group_mapping_dead_lettered_messages_total\n{queue, event_type, reason} — retries_exhausted (5th delivery)\nand permanent rejects forwarded to the DLQ"]
        p12["iam_group_mapping_request_timeouts_total\n{route} — handler answered 503 REQUEST_TIMEOUT\n(respondDomainError, pre-initialized per route)"]
    end

    subgraph otel["OpenTelemetry Traces"]
        ot1["HTTP server span per request\n(gincommon.TracingMiddleware) + child spans per\nservice method (tracer.Start in GroupMappingService /\nOffboardingService / OffboardingConsumer) + pgcommon's\nown db.query spans (Config.Tracer)"]
        ot2["OTLP/gRPC export\n→ OTEL_EXPORTER_OTLP_ENDPOINT\n(bootstrapped by gincommon.InitTracingWithConfig, cmd/group-mapping/telemetry.go)"]
    end

    subgraph logs["Structured Logs  (Zap, via platform-gincommon)"]
        l1["http_request log (gincommon)\n· fields: trace_id, request_id, tenant_id, user_id, method,\n  route, status, duration_ms"]
        l2["panic recovered log (gincommon)\n· level: Error · fields: error_category, panic, stack, route"]
        l3["events: receive failed / duplicate delivery / cascade\ncomplete log lines (consumer + OffboardingService,\nobservability.LogField* constants)"]
    end

    subgraph db_obs["Database"]
        db1["pgx pool (platform-pgcommon)\n· withTenantTx wraps every tenant-scoped query\n· connection pooling safe under PgBouncer\n  transaction-pooling mode\n· Config.Tracer emits db.query spans\n· pgmetrics: platform_db_* {pool}, e.g.\n  platform_db_queries_total, platform_db_query_duration_seconds\n· Config.Logger (LoggerAdapter) routes slow-query\n  WARNs through the same Zap sink as everything else"]
    end

    subgraph bg["Background goroutines (cmd/group-mapping/main.go)"]
        cleanup["runProcessedEventsCleanup\n· DELETE FROM processed_events WHERE processed_at < now() - retention\n· first sweep at startup after ≤1m jitter, then hourly\n  (ProcessedEventsCleanupInterval), 8-day retention\n· keeps the idempotency table from growing unbounded"]
        auditrunner["auditoutbox.Runner (platform-audit, started only with AUDIT_DRAINER_DATABASE_URL)\n· drains pending_audit_entries on the audit_drainer pool\n  (group_mapping_audit_drainer, NOBYPASSRLS) → Audit Log AL-5, with retries\n· platform_audit_* backlog / delivery / heartbeat metrics\n· Runner.Alive in /healthz (liveness), never /readyz"]
    end

    obs_mw --> ot1
    ot1 --> ot2
    obs_mw --> p1
    obs_mw --> p2
    obs_mw --> p2b
    obs_mw --> l1
    obs_mw --> l2
    reqctx --> logs
```

> Source: [`docs/architecture/mermaid/observability-stack.mmd`](docs/architecture/mermaid/observability-stack.mmd)

Metrics follow the Enterprise Platform Observability Standard; [`docs/observability/README.md`](docs/observability/README.md) explains how, and [`deploy/monitoring/metrics-inventory.yaml`](deploy/monitoring/metrics-inventory.yaml) is the contract. Tier 1 (`platform_*`) comes only from the libraries: `platform_http_*`, `platform_build_info`, and `platform_unclassified_errors_total{transport}` (platform-gincommon v2.0.0), `platform_messages_*`, `platform_retry_total`, `platform_dlq_messages_total`, `platform_duplicate_messages_total`, and the queue/DLQ backlog gauges `platform_queue_depth`/`platform_dlq_depth` (platform-events v2.1.0, `WithQueueDepthMetrics` every `SQS_QUEUE_DEPTH_INTERVAL`; registry-proposed, so they are graphed on the dashboards but the backlog alerts keep reading CloudWatch until ratification), `platform_db_*`, labelled `pool` (platform-pgcommon v2.0.2; the audit runner's pool is `audit_drainer`), and the 17 `platform_audit_*` families (platform-audit v0.1.0, `audit.InitMetrics` with the same identity; alerted on by the library's vendored rules in `templates/prometheusrule-platform-audit.yaml`). Tier 2 (`iam_*`) has none adopted. Tier 3 is the twelve `iam_group_mapping_*` collectors in `internal/observability/metrics.go` (eleven counters/gauges + one histogram: `iam_group_mapping_catalog_request_seconds{outcome}`), built with gincommon's constructors on `gincommon.MetricsRegisterer()`, which `events.InitMetrics`, `pgmetrics.InitWithIdentity` and `audit.InitMetrics` also register on, so one scrape of `METRICS_PORT` serves all of them.

Every series carries `domain="iam"`, `service` (`APP_NAME`, else `group-mapping`) and `environment` (`ENVIRONMENT` normalized to `dev`/`test`/`staging`/`prod` by `observability.MetricsEnvironment`), injected once in `cmd/group-mapping/telemetry.go` and passed as the same identity to the three libraries. `version` is only on `platform_build_info`, by design: join on it to break a query down by build. The `go_*`/`process_*`/`promhttp_*` runtime families carry none and are exempt. `cmd/group-mapping/metrics_contract_test.go` checks the real `/metrics` wiring against the inventory, and `.github/scripts/check-metrics-standard.py` (`make metrics-check`, `validate-chart.sh`) checks the inventory against the registry mirror and every rule, dashboard and HPA reference against the inventory. [`docs/observability/metric-registry.md`](docs/observability/metric-registry.md) is generated from these files by `make metrics-inventory`; CI fails when it is stale.

The pre-standard names were removed outright, with no compatibility period: no `group_mapping_*` metric, no `group_mapping:*` recording-rule alias and no `group_mapping_requests_per_second` HPA alias is served. [`docs/observability/migration.md`](docs/observability/migration.md) maps the old names to their replacements. Every alert's `runbook_url` resolves to a heading in [`docs/observability/runbooks.md`](docs/observability/runbooks.md).

## Concurrency

There is no per-row optimistic-locking `WHERE ... AND record_version = $n` anywhere in this codebase. `record_version` exists purely as an audit column, bumped by the `touch_row()` trigger (`internal/adapter/outbound/postgres/migrations/0001_init.up.sql`) — today only by the dept-role repository's retained-but-changed `role_code` UPDATE pass and the tenant-role repository's retained-but-changed `role_id` UPDATE pass (ADR-0009).

The actual concurrency control is a transaction-scoped advisory lock, `pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))` (`lockTenantTable`, `tenanttx.go`), taken first in every `ReplaceMappings` and `DeleteTenantMappings` transaction, before the current-state read (see [Reconcile write flow](#reconcile-write-flow)). Two concurrent `PUT`s for the same tenant and mapping type serialize on it rather than racing to compute conflicting `{toInsert, toDelete}` sets. It replaced `SELECT ... FOR UPDATE`, which locks nothing on a tenant with no rows and, under READ COMMITTED, never shows a waiter rows a concurrent transaction inserted. Being transaction-scoped, it is safe under PgBouncer transaction pooling.

Every transaction also sets `statement_timeout`/`lock_timeout` transaction-locally (`PG_STATEMENT_TIMEOUT`/`PG_LOCK_TIMEOUT`, defaults 5s/3s — honored with `DATABASE_URL` and behind PgBouncer). `PG_LOCK_TIMEOUT` must be non-zero and less than `PG_STATEMENT_TIMEOUT` (startup fails otherwise), so a lock wait gives up before the statement does. A reconcile-lock waiter that exceeds `lock_timeout` (`55P03` raised by `lockTenantTable` itself), a residual `23505` unique violation, or a deadlock/serialization failure (`40P01`/`40001`) that exhausted `RunInTxWithRetryOpts`' attempts surfaces as `409 MAPPING_CONFLICT` — a retryable concurrent-write signal, not a 500. A query cancellation (`57014`) or an expired deadline is checked first and is `503 REQUEST_TIMEOUT` — including a deadline that expires during a retry backoff, which pgcommon returns wrapping both the context error and the last deadlock/serialization failure. A `55P03` from any *other* lock wait (e.g. a read behind a migration's DDL lock) is a database-side stall: `503 DB_UNAVAILABLE`. Inserts and updates are each one statement over `unnest()`ed arrays, so the lock is held for a bounded number of round trips regardless of body size.

## Failure domains

| Dependency | Failure mode | Effect |
|---|---|---|
| PostgreSQL | unreachable | `/readyz` returns 503 (the only dependency that gates readiness) and `iam_group_mapping_db_up` drops to 0; all reads/writes fail (`503 DB_UNAVAILABLE`, including a request that lands after shutdown closed the pool); RLS never bypassed even under connection errors |
| PostgreSQL | pool saturated (every connection acquired) | `/readyz` uses pgcommon's `Pool.Health`: a saturated pool whose server answered a query within the last 10s reports ready without pinging (pinging through a full pool timed out on every pod at once under login load); otherwise it is pinged, so a pool stuck on a hung database fails. Every result except that saturated-and-recently-alive shortcut (`Saturated && Healthy`) comes from a real ping and sets `iam_group_mapping_db_up`, so a saturated pool whose server stopped answering drives it to 0 |
| Valkey | unreachable | `/readyz` reports `"degraded"` but stays 200; GM-1/3/6 reads fall through to Postgres (GM-I1 never uses the cache anyway); GM-4 catalog validation falls through to a live Catalog Service call; writes proceed, cache invalidation is logged and swallowed |
| Catalog Service | unreachable | GM-4 `PUT` fails closed with `ErrCatalogUnavailable` (503, cause kept via `domain.WithCause`) if `gm:departments` is also cold — no write is applied without a validated department list. `/readyz` reports it `"degraded"` without failing, so GM-I1 and every other route keep serving; its check answers without I/O after a successful fetch within 10 minutes, otherwise refreshes, and treats any non-200 (incl. 401/403) as unhealthy |
| SQS (`tenant-lifecycle-groupmap-q`) | consumer down or erroring | Messages redeliver (SQS visibility timeout) up to 5 times; on the 5th `DeadLetterHandler` logs and counts it (`WithMaxReceiveCount(4)`) and platform-events forwards it to the DLQ (`WithDLQForwarding`), with SQS's `maxReceiveCount=5` redrive as the backstop; no data loss, cascade delay only |
| Producer (Core) publishing Glue-encoded | `dataschema` set, `data` = base64 Glue wire format | The consumer's `GlueDecodeCodec` (`events.WithConsumerCodec`) strips the header before `Handle` — no registry lookup, no AWS permission. Without it every such message would fail decode and land in the DLQ with the cascade never run |
| Audit Log (iam-audit-log) | unreachable, 5xx, or not admitting this service | Writes are unaffected: entries wait in `pending_audit_entries` and the outbox runner retries; the backlog gauges and `PlatformAudit*` alerts report it. Never part of `/readyz` |
| This service, entirely down | — | No other service is blocked: nothing publishes to this service, and the only caller of GM-I1 (JIT resolution) is on a login-time path, not every request |

## Key invariants

- **Full-replacement, not merge.** A `PUT` body is the tenant's complete desired state for that mapping type. Omitting a row from the body deletes it.
- **Idempotent PUT.** Submitting the same desired set twice produces zero writes the second time (`Reconcile` returns empty `{toInsert, toDelete}`).
- **RLS is fail-closed, not fail-open.** A missing or unbound `app.tenant_id` GUC excludes every row on read and rejects every write — it can never accidentally return another tenant's data.
- **`group_mapping_app` never has `BYPASSRLS`.** No migration may grant it, at any point; `0001_init` refuses a pre-existing role that has it (or `SUPERUSER`).
- **One case-folding authority.** `domain.GroupKey` computes every match key; nothing folds case in SQL.
- **GM-I1 only on `INTERNAL_HTTP_PORT`.** The public listener never routes `/internal/*`.
- **An audit entry exists iff its write commits.** GM-2/GM-4/GM-5 and the purge cascade enqueue their AL-5 entry in their own transaction; Audit Log availability never affects a write.
- **Zero events published.** This service has no event outbox (platform-audit's `pending_audit_entries` is an audit outbox, delivered to Audit Log over HTTP), no SNS producer, no Glue schema registration. If a future requirement needs it to publish, that is a new architectural component, not an extension of the existing consumer.
- **Idempotent event consumption.** `processed_events` guarantees a redelivered `TenantMembershipsPurged` never re-runs a completed cascade; `MarkProcessed` only happens after `HandleTenantOffboarded` returns `nil`.
- **A `member`-equivalent role can never be assigned via a group mapping** (`ErrInvalidRole`) — membership itself is owned by a different service; the check is enforced at the application layer via the `gm:roles` cache (the DB `chk_gtrm_no_member` constraint on `role_code` is gone as of migration 0003).

## Deployment

### Container image — one binary

Unlike sibling services that ship a separate CronJob-dispatched binary, this repo produces exactly one image: `cmd/group-mapping` is both the `ENTRYPOINT` and the process that runs the HTTP server *and* the in-process SQS consumer *and* the platform-audit outbox runner *and* the hourly `runProcessedEventsCleanup` goroutine — there is no `cmd/reconciler`-equivalent, because there is nothing to reconcile on a schedule (see [Helm chart](#helm-chart) below).

Two-stage `Dockerfile`: `golang:1.26.10-bookworm` builder (digest-pinned), runtime is `gcr.io/distroless/static-debian13:nonroot` (no shell, `USER nonroot:nonroot`) — only the compiled `/group-mapping` binary is copied in, which is why `api/asyncapi.yaml` is compiled in via `//go:embed` rather than read from disk at runtime, matching every other embedded asset in this codebase (migrations, Swagger docs).

### Helm chart

`deploy/helm/group-mapping/` renders one `Deployment` and, deliberately, **no `CronJob` template** — this service's only periodic work (`processed_events` retention pruning, and platform-audit's outbox runner draining `pending_audit_entries`) runs as in-process goroutines (the cleanup: a startup sweep, then an hourly ticker) inside the same pod, not a separately-scheduled job, since there's no separate binary for a CronJob to dispatch. HPA: `minReplicas: 2` / `maxReplicas: 10`, CPU 70% (memory scaling opt-in, default off — Go returns heap lazily, so memory does not track load), plus an optional RPS-based scaling metric (`autoscaling.targetRPSPerReplica`, off by default — set > 0 and apply `deploy/monitoring/prometheus-adapter-rule.yaml` to enable it). PDB `maxUnavailable: 1`. Preferred per-hostname anti-affinity plus zone/hostname topology spread (`ScheduleAnyway`); `image.digest` pins the image. `terminationGracePeriodSeconds: 90` — a 5 s `preStop` sleep (lets the pod drain from the Service's endpoint list before `SIGTERM`) plus the shutdown sequence in `main.go`: HTTP and internal servers `Shutdown` concurrently (`httpShutdownTimeout` 20s, longer than the 15s request timeout) → metrics server `Shutdown` → SQS consumer `Stop()`, with the audit outbox runner's `Stop` in parallel (`auditStopTimeout` 10s, adds nothing to the worst case) → catalog consumer `Stop()` (12s) → deferred audit drainer pool `DrainAndClose` (2s) and Postgres pool `DrainAndClose` (10s) — 84s worst case with the preStop, 6s under the grace period → Valkey client `Close()` → tracer/logger flush. NetworkPolicy splits the ports: the gateway may reach only `service.httpPort` (public `/api/v1`), the explicit `networkPolicy.internalCallers` allowlist only `service.internalPort` (GM-I1) — the chart refuses to render with an empty list unless `allowNoInternalCallers=true` — and the monitoring namespace only `/metrics`; egress is per-dependency (`networkPolicy.egress.*.to` peers for Postgres, Valkey, the Catalog Service, Audit Log (`egress.auditLog`, 8080), AWS SQS on 443 — receive-only, no SNS — and the OTel collector; an empty `to` leaves that port open), with DNS limited to kube-dns. Because GM-I1 has its own port, L4 policy alone keeps internal callers off the header-trusting tenant-admin API. Istio `mesh.yaml` adds identity on top (`AuthorizationPolicy` by SPIFFE principal per port, `PeerAuthentication` STRICT); `strictProduction` requires both unless `mesh.acknowledgeNoMesh=true`, requires app credentials via `existingSecret`, and every ingress/HTTPRoute path must start with `/api/`. A public HTTPRoute requires `ingress.gateway.jwt.providers`, whose `claimToHeaders` set `x-user-id`/`x-tenant-id`/`x-tenant-roles` after Envoy strips client-supplied copies; rendering fails without one unless `allowUnauthenticated`.

### Migration safety

Migrations are embedded in the binary and applied via `platform-pgcommon/v2/pkg/migrate.Runner`. Under Helm they run in a **pre-install/pre-upgrade hook Job** (`templates/migration-job.yaml`: same image, `MIGRATE_ONLY=true` — migrate, then exit; own hook ServiceAccount, Secret and NetworkPolicy), so a failed migration fails the release before any pod rolls, and the DDL-role `MIGRATION_DATABASE_URL` never lives in the long-running app pods (they get `RUN_MIGRATIONS=false`). Without the Job (`migration.enabled=false`, or local dev) the server migrates in-process at startup — **before** `pgcommon.NewPool` opens the app-role pool: the migration is what creates the `group_mapping_app` role (`NOLOGIN`, password set out of band) on a fresh database, and `pgcommon.NewPool` eagerly `Ping()`s the pool it opens, so opening the app pool first would fail on every genuinely fresh database (LLD revision 2.14). `MIGRATION_DATABASE_URL` must be a direct, non-PgBouncer DSN, and is required whenever `MIGRATE_ONLY` or `RUN_MIGRATIONS` is true (startup fails without it — there is no fallback to `DATABASE_URL`, and the chart refuses `migration.enabled=false` without `migration.existingSecret` or `MIGRATION_DATABASE_URL` in `envFromSecret`, which it then renders as a required key so a missing one fails at container creation), because the runner's advisory lock is session-scoped and breaks under transaction pooling — concurrent runners serialize on that lock instead of racing. It is used verbatim: migrations never inherit the 5s request-path `PG_STATEMENT_TIMEOUT`.

`0001_init` holds the service's own schema, including the `group_key` columns and their case-insensitive unique indexes; `0002_audit_outbox` adds the RLS, grants and `group_mapping_audit_drainer` role for the library-owned `pending_audit_entries` (and fails if the table is missing, so the library schema always comes first). The service has never been deployed, so its own schema changes are still folded into `0001_init`; once a real environment exists, migrations become additive only.

## Testing strategy

- **Unit** (beside production code, no Docker) — `internal/core/domain/reconcile_test.go` (the generic diff algorithm in isolation); `internal/core/service/{group_mapping_service,offboarding_service}_test.go` (fully mocked ports — validation branches, cache-hit/miss paths, GM-I1's cache-bypass invariant); `internal/adapter/inbound/http/*_test.go` (`router_test.go`, `security_test.go`, `input_validation_test.go`, `method_allowed_test.go`, `health_infrastructure_test.go`, `resolution_test.go`, `contract_response_test.go`, `org_membership_contract_test.go`, `asyncapi_catalog_internal_test.go` — functional `fake*` mocks of every port); `internal/adapter/outbound/postgres/{tenanttx,logger_adapter}_test.go` (pure-logic branches — SQLSTATE classification — that don't need a live database); `internal/adapter/inbound/consumer/{offboarding_consumer,pipeline,schema_validator_internal}_test.go` (Handle, DLQ routing of permanent rejects, the embedded consumed schema); `internal/observability/{metrics,logging,tracing,facade_internal}_test.go` (the gincommon-backed logging/tracing/metrics facade).

- **RLS** (`test/rls/`, testcontainers-go, real Postgres, full migration suite) — `TestRLS_MissingTenantGUC_ReturnsZeroRows`, `TestRLS_CrossTenantRead_Denied`, `TestRLS_CrossTenantWrite_Denied`, `TestRLS_CrossTenantUpdate_Denied`, and the critical `TestRLS_NoGUCLeakageAcrossPooledConnection` — two transactions back-to-back on one pooled connection, the second with no GUC bound at all, proving the `NULLIF(current_setting(...), '')` fail-closed cast (see [RLS and GUC injection](#row-level-security-rls-and-guc-injection)) actually holds under PgBouncer-style connection reuse, not just in theory. `test/rls/repository_path_test.go` drives the real repositories through `withTenantTx` (not hand-written SQL) and covers the DELETE policy.

- **Integration** (`test/integration/`, testcontainers, real Postgres + Valkey, and floci for SQS) — the consumer against real SQS (`consumer_floci_test.go`, `consumer_dlq_floci_test.go`: Glue decoding, DLQ forwarding of rejects, malformed bodies and last deliveries; `consumer_queue_depth_floci_test.go`: the `platform_queue_depth`/`platform_dlq_depth` gauges); database fault injection (`db_fault_test.go`, one throwaway database per fault); the audit outbox (`audit_outbox_test.go`: one entry per committed PUT and none on rollback, RLS on `pending_audit_entries`, oversized-metadata truncation, purge redelivery, runner delivery as `group_mapping_audit_drainer` to `audittest.Server`, and `audittest.RequireKnownTypes` over every emitted type);  `TestCache_*` (round-trip and connection-error handling for both cache regions); `TestTrigger_*` (`record_version` behavior — new row starts at 1, a reconcile-retained row's version stays put, an identical write is a no-op, delete-and-reinsert gets a fresh version); `TestService_*` (`ReplaceDeptMappings` against a real Catalog Service double, real cache invalidation); `TestInboxStore_AsAppRole` (platform-events inbox ledger on the app-role pool: lifecycle, per-consumer isolation, retention pruning); `hardening_test.go` (concurrent first PUTs serialize on the advisory lock, the case-insensitive unique index, `23505`/reconcile-lock `55P03` → `mapping_conflict`, `lock_timeout` enforcement, the cache invalidation fence); `readiness_fixes_test.go` (closed pool → `503 DB_UNAVAILABLE`, non-ASCII case folding resolving across case, the migration refusing a `BYPASSRLS` app role). `consumer_floci_test.go` / `consumer_dlq_floci_test.go` run the real consumer options and DLQ forwarding against floci SQS. Unit additions: `cmd/group-mapping/metrics_contract_test.go` (the real `/metrics` wiring against `deploy/monitoring/metrics-inventory.yaml`: types, labels, required identity labels, `version` only on `platform_build_info`), `cmd/group-mapping/config_test.go` (startup validation — booleans, `ENVIRONMENT`, ports, timeout ordering, `PG_BOUNCER_MODE`), `cmd/group-mapping/readiness_test.go` (`dbReadiness` — saturated pool reports ready without a ping, `iam_group_mapping_db_up`) and `internal/adapter/inbound/http/request_hardening_test.go` (required `mappings`/`groups`, size caps, trimming, case-insensitive duplicates); catalogclient refetch and response-limit tests.

- **E2E** (`test/e2e/`, `-tags=e2e`) — `TestE2E_ConfigureThenResolve_AlwaysReadsLive` and `TestE2E_ConfigureThenList_PopulatesAndHitsAdminCache` wire the real `httpadapter.NewRouter` (the same function `cmd/group-mapping/main.go` calls), so the e2e suite and production share one route table by construction rather than a hand-copied duplicate that could drift.

- **Smoke** (CI only, `.github/scripts/smoke-tests.sh`) — a Docker-image gate, not a functional test: image size ≤ 200 MB plus a startup-gate check that the built image exits with exactly code 1 and prints the expected `loadConfig` messages on missing required env vars and on an invalid boolean/`ENVIRONMENT`.

Coverage is measured over `./internal/...` via `make cover-func`/`make cover`, merging unit + integration + RLS profiles (`scripts/merge_coverage.py`). `.github/scripts/coverage-gate.sh` enforces `COVERAGE_THRESHOLD` (98%; merged coverage ~99.8%) — unlike a sibling service whose own gate sits unmet against its actual coverage, this service's merged coverage runs **above** the gate today (~95.2%), so `make test-ci` genuinely passes rather than needing an explicit downward pin to match reality.

## Event contract governance

Two sections a producing service's architecture doc would carry here — a **consumer conformance checklist** (guidance for services subscribing to *this* service's events) and a **schema lifecycle** (governance tooling for a schema registry this service publishes to) — do not apply, stated explicitly rather than left as a silent gap: this service publishes zero events, so there is no one to write a consumer checklist for, and no Glue/`platform-schemagov` integration anywhere in this codebase (no `GLUE_REGISTRY_*` config, no `.github/workflows/{schema-registry,schema-prune,schema-health-quarterly,freeze-watchdog}.yml`). The one governance concern that *does* apply runs in the opposite direction — this service is itself a **consumer** with a schema dependency on someone else's producer — and is already covered in full under [Schema dependency on the producer](#schema-dependency-on-the-producer) above.

## Threat model (brief)

| Threat | Mitigation |
|---|---|
| Cross-tenant data read/write via a bug that forgets a `WHERE tenant_id = ?` clause | PostgreSQL RLS with `FORCE ROW LEVEL SECURITY`, fail-closed GUC binding — the database enforces isolation independent of application code |
| An authenticated `tenant_admin`/`tenant_owner` for tenant A reading or writing tenant B's mappings by naming tenant B in the `:id` path parameter | `requireOwnTenant` middleware (`router.go`) rejects with `403 forbidden` unless `rc.TenantID` (gateway-verified) equals `:id`, before RLS ever binds a GUC — RLS enforces whatever tenant id it's given, so this check has to happen first (LLD GM-D9, §5.2/§10.1/§10.4) |
| A pooled connection (PgBouncer) leaking one tenant's GUC into the next tenant's transaction | `SELECT set_config(..., true)` binds the GUC as transaction-local, not session-local; verified by `TestRLS_NoGUCLeakageAcrossPooledConnection` |
| Privilege escalation via the runtime DB role | `group_mapping_app` created `NOBYPASSRLS`, `NOLOGIN`, no checked-in password (provisioned out of band); the migration refuses an existing `SUPERUSER`/`BYPASSRLS` role and revokes `CREATE` on `public` from `PUBLIC`; production startup refuses the dev password; PR checklist requires confirming no migration widens this |
| Escalating a group mapping to grant membership | GM-5: `role_id` resolving to the `member` Catalog role UUID is rejected by `validateRoles` (service layer, `gm:roles` cache) before any DB call; ADR-0009 — the old DB `chk_gtrm_no_member` CHECK is removed by migration 0004 |
| A `tenant_admin` mapping a group it belongs to onto `tenant_owner` (or stripping an owner by omission) | Ownership rule: only a `tenant_owner` may add, change, or remove `tenant_owner` mappings; checked under the reconcile lock against the current rows → `403 ROLE_ASSIGNMENT_FORBIDDEN` (`domain.CheckOwnerMappingsUnchanged`) |
| A malformed or mis-addressed purge event deleting the wrong tenant | Exact `type` match required (empty type → error → DLQ), and a payload `tenant_id` that differs from the envelope's is rejected; malformed/DLQ'd purge messages page (`GroupMappingPurgeMessageMalformed` / `…DeadLettered`) |
| Replayed/duplicated `TenantMembershipsPurged` delivery | `processed_events` idempotency ledger, checked before and recorded after the cascade |
| Unauthenticated access to the internal JIT resolution endpoint | mTLS-only network path (no RBAC check in-process — the network boundary is the control): its own listener (`INTERNAL_HTTP_PORT`), NetworkPolicy `internalCallers` allowlist on that port only, Istio `AuthorizationPolicy` by principal (required under `strictProduction` unless `mesh.acknowledgeNoMesh`) |
| An internal caller forging `x-tenant-roles: tenant_owner` against the tenant-admin API | GM-I1 no longer shares a port with `/api/v1`: internal callers are granted `INTERNAL_HTTP_PORT` only, which serves nothing but GM-I1 |
| A config typo silently disabling production guards (`ENVIRONMENT=prod`, `MIGRATE_ONLY=1`, `VALKEY_TLS=True`) | `ENVIRONMENT` is a closed set and booleans are parsed with `strconv.ParseBool`; anything else fails startup |
| A stale purge redriven after its dedup record expired wiping a re-onboarded tenant | Envelopes older than 8 days (the `processed_events` retention) are refused → DLQ for an operator decision |
| **Accepted gap:** a `PUT` with a still-valid token after `TenantMembershipsPurged` recreating a purged tenant's rows | Not mitigated — there is no tombstone table, so a late admin write after the purge re-creates mappings for the offboarded tenant. Closing it needs a product decision on re-onboarding semantics (tombstone vs. allowing re-onboarding under the same id) |
| Forged `x-tenant-id`/`x-user-id`/`x-tenant-roles` on a public route | Gateway JWT validation with `claimToHeaders` — Envoy strips client-supplied copies before setting them from the verified claim; the chart refuses an unauthenticated public route unless explicitly overridden |
| Concurrent PUTs to the same tenant producing a merged or corrupt state | Per-tenant advisory lock; bounded wait (`lock_timeout` < `statement_timeout`) → `409 MAPPING_CONFLICT` |
| A non-owner altering an owner mapping by case-only rename | `CheckOwnerMappingsUnchanged` compares `tenant_owner` group names exactly (NFC-normalized), not by `GroupKey` |
| Exposure of the interactive docs surface (Swagger UI / AsyncAPI catalog) in production | Off by default (`DOCS_ENABLED`); enabling it requires the bearer-token gate (`DOCS_AUTH_TOKEN`, constant-time compare — startup refuses otherwise), CSP + `X-Frame-Options` + `X-Content-Type-Options` on every docs response |

## Developer tools

- **Swagger UI** at `/swagger/index.html` — BCBP-themed (dark, purple/magenta gradient), generated from handler annotations via `make swag`; the only REST API doc surface (no hand-maintained OpenAPI spec).
- **AsyncAPI event catalog** at `/asyncapi` — same theme, renders `api.AsyncAPISpec` (the embedded `api/asyncapi.yaml`), grouped into "Published Messages"/"Consumed Messages" sections by the spec's `components.tags`; only "Consumed Messages" (`TenantMembershipsPurged`, `DepartmentCatalogChanged`) has any content.
- **Landing page** at `/` — links to both UIs and the raw AsyncAPI spec (`/asyncapi.yaml`).
- **`make docs-serve`** — runs the service and prints every doc URL.
- **`.githooks/pre-push`** — local push gate: builds the Docker image (`linux/amd64`) and runs a Trivy CVE scan (CRITICAL/HIGH/UNKNOWN, fixed CVEs only), mirroring the CI `trivy` job. Installed by `make setup` / `make install-hooks`. Skip once with `SKIP_TRIVY=1 git push` or `--no-verify` when Docker is unavailable; `make trivy` runs it standalone.
- **Claude Code automations** (`.claude/`) — pre-configured for Claude Code sessions: a `PreToolUse` guard hook (`guard-invariants.sh`) that blocks edits violating eight service invariants before they reach CI; a `PostToolUse` gofmt hook; a `metrics-contract-reviewer` subagent for observability-contract review; and a `/pre-pr` skill that runs all 10 local CI gates before pushing.

## Session-specific decisions

A small number of judgment calls and bug fixes came out of a post-implementation production-readiness review, none changing any invariant or endpoint contract — each is documented at its point of impact in the code as well as here:

1. **`ApplyStatementTimeout`'s query-string separator.** `internal/adapter/outbound/postgres/dsn.go` unconditionally appended `&options=...` to a DSN when `PG_STATEMENT_TIMEOUT` was set, assuming the DSN already had a `?`-prefixed query string. Every DSN this service ships in `.env.example`/Helm values does (`?sslmode=...`), which masked the bug — but a `MIGRATION_DATABASE_URL` supplied as a bare `postgres://user:pass@host:5432/db` (a normal way to hand a DSN via a secrets manager) would produce a malformed `.../db&options=...` DSN with no preceding `?`, breaking the in-process migration step this service's own startup depends on (see [Migration safety](#migration-safety)) on a genuinely fresh deploy. Fixed to pick `?` vs `&` based on whether the DSN already carries a query string; covered by `TestApplyStatementTimeout_BareDSNWithNoQueryString`. *(Later superseded: `dsn.go` was removed. DSNs come from `pgcommon.ConfigFromEnv`/`MigrationDSNFromEnv` with no timeout options, and timeouts are pgcommon's per-transaction `Config.StatementTimeout`/`LockTimeout`.)*.
2. **SQLSTATE classification by structured code, not error text.** `tenanttx.go`'s `isOperatorOrSystemErrorSQLState` (SQLSTATE class 57/58 → `db_unavailable`, 503) substring-matched the *formatted* error text for `"SQLSTATE 57"`/`"SQLSTATE 58"` rather than inspecting `*pgconn.PgError.Code` directly. This conflated `query_canceled` (57014 — what Postgres reports when the `PG_STATEMENT_TIMEOUT` introduced above actually fires on a slow-but-healthy query) with a genuine connectivity/resource outage, making an ordinary statement timeout indistinguishable from a real incident in monitoring. Fixed to classify via `errors.As(err, &pgconn.PgError{})` and `.Code`, with `query_canceled` explicitly excluded; covered by `TestWrapConnErr_QueryCanceledPassesThrough` and `TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText`.
3. **`ObservabilityMiddlewares`' `ServiceName` resolved independently in two places.** `cmd/group-mapping/telemetry.go`'s composition-root call resolved `ServiceName` from `APP_NAME` (falling back to a constant); `router.go`'s own call hardcoded the constant directly. The two would silently disagree whenever `APP_NAME` was customized (e.g. a per-cell deployment), splitting metrics/traces/logs across two different `service` labels for the same process. Fixed by giving `router.go` its own `resolveServiceName()` that resolves `APP_NAME` the same way.
4. **`setupTelemetry` mutated its own process environment.** A prior revision called `os.Setenv` on `APP_ENV`/`APP_NAME`/`OTEL_SERVICE_NAME`/`BUILD_VERSION` purely to feed `gincommon.InitTracingFromEnv`'s own env-reading, even though every one of those values was already known in Go at that point (and every real deployment already sets them explicitly in `.env.example`/Helm values, so the fallback logic was doing nothing in practice). Replaced with a direct `gincommon.InitTracing(service, version, endpoint)` call — same resolved values, no global mutable-state side effect for other code to observe during or after startup. *(Later superseded: tracing now starts with `gincommon.InitTracingWithConfig(TracingConfig{ServiceName, BuildVersion, Domain, Environment, Logger, Tracing.Endpoint})`, the same identity metrics carry.)*
5. **`processed_events` retention floored to whole days.** `inbox.Store.Prune` (platform-events)/`Prune` converted the caller's `time.Duration` retention to `int(retention.Hours()/24)` before building the `make_interval(days => $1)` cutoff — a sub-day retention (e.g. 90 minutes, plausible in a test or a future non-default config) silently rounded up to a full day, deleting nothing until 24h had passed regardless of what was actually requested. `Prune` now takes `time.Duration` straight through to `make_interval(secs => $1)`, honoring the exact value; covered at the time by the integration test `TestProcessedEventsRepository_CleanupExpired_HonorsSubDayPrecision` against a real Postgres. *(Later superseded: dedup moved to platform-events' inbox, that repository and its test were removed, and `inbox.Store.Prune` takes the duration the same way; `TestInboxStore_AsAppRole` covers retention pruning.)*

## Documentation assets

| Document | Purpose |
|---|---|
| [README.md](README.md) | Public contract: endpoints, environment variables, local dev, Docker |
| ARCHITECTURE.md (this file) | Internal design: layers, flows, RLS, observability, invariants |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Development setup, extending the service, testing, PR process |
| [CHANGELOG.md](CHANGELOG.md) | Keep a Changelog — required entry under `[Unreleased]` for any change touching `cmd/`, `internal/`, `api/`, or `deploy/` |
| [docs/architecture/README.md](docs/architecture/README.md) | Index of the Mermaid source files embedded above |
| [docs/observability/README.md](docs/observability/README.md) | How the observability standard is applied: tiers, identity labels, library metrics, CI enforcement, governance, SLOs, HPA |
| [docs/observability/metric-registry.md](docs/observability/metric-registry.md) | Generated (`make metrics-inventory`) metric, label, rule and alert reference — never hand-edited |
| [docs/observability/migration.md](docs/observability/migration.md) | Removed pre-standard metric names → their replacements |
| [docs/observability/runbooks.md](docs/observability/runbooks.md) | One runbook per alert; every `runbook_url` points here |
| [docs/runbooks.md](docs/runbooks.md) | Operational procedures: deploy/rollback, startup refused, stale purge refused, accepted risks, backup/restore |
| [api/asyncapi.yaml](api/asyncapi.yaml) | Hand-maintained source-of-truth spec, embedded exactly once by `api/embed.go` and served at `/asyncapi.yaml` — the REST contract has no equivalent; `docs/swagger/` (generated) is the only REST API doc surface |
| [.claude/CLAUDE.md](.claude/CLAUDE.md) | Codebase guidance for Claude Code: commands, package layout, key files |
| [.claude/database.md](.claude/database.md) | Full table/enum/RLS/pool/migration/trigger catalogue (see [Data model overview](#data-model-overview)) |
| [.claude/api-and-events.md](.claude/api-and-events.md) | Endpoint catalogue, cache keys/TTLs, the one consumed event, AsyncAPI contract |
| [.claude/flows-and-concurrency.md](.claude/flows-and-concurrency.md) | Reconcile algorithm, write flows, department validation, JIT resolution, offboarding cascade |
| [.claude/operations.md](.claude/operations.md) | Security, observability, configuration, CI/CD |
| [.claude/development-guide.md](.claude/development-guide.md) | Design decisions, extending the service, workflow, troubleshooting, error codes |
| [docs/lld/iam-lld-group-mapping-jit-config-service.md](docs/lld/iam-lld-group-mapping-jit-config-service.md) | Full Low-Level Design — §16 open-question register, §17 error taxonomy, §19 migration strategy, §22 decision register |
