# CLAUDE.md

This file provides guidance to Claude Code when working with the **Group Mapping & JIT Config Service** (`iam-group-mapping`, module `github.com/bcbp/group-mapping-jit-config`), a Go microservice in the IAM subsystem.

## What This Repo Is

`iam-group-mapping` is the **system of record** for three small tenant-scoped Postgres tables — `group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings` — that map an IdP (Keycloak) group name to a department/role for a tenant. It answers exactly one question: **"given these IdP group names, what departments/roles do they map to for this tenant?"**

**Key responsibilities:**
- Six tenant-admin `GET`/`PUT` endpoints (GM-1..GM-6) — every `PUT` is a **full-replacement reconcile**: the request body is the complete desired state, and the service computes the minimal insert/delete/update diff.
- One internal, mTLS-only JIT resolution endpoint (GM-I1) — called by other services at login/token-issuance time to resolve a caller's groups into mappings. Deliberately never cached.
- Consumes exactly one event (`TenantMembershipsPurged`) to cascade-delete a tenant's mappings when it leaves the platform.

**Does NOT own:** group *membership* itself (some other service does), authorization decisions (this service only reports what a group maps to; the caller applies it), department data (Catalog Service owns that — this service only validates IDs against it).

**Publishes zero events.** There is no outbox table and no SNS/EventBridge producer anywhere in this codebase — this is a deliberate, documented design choice (see `api/asyncapi.yaml`'s top-level description), not an oversight. Do not add one without updating that doc and the AsyncAPI `published` tag.

## Common Commands

```bash
make setup             # Copy .env.example -> .env, install .githooks/pre-commit (run once before anything else)
make docker-up         # Start PostgreSQL + Valkey + LocalStack (Docker required)
make docker-down       # Stop containers
make compose-up        # Full stack incl. the service itself, built fresh
make compose-down      # Full stack down, drops volumes too
make run               # Kill anything on HTTP_PORT, source .env, run the service on :8080
                        #   (migrations run in-process at startup — no separate migrate step)
make build             # CGO_ENABLED=0 build to bin/group-mapping (+ tagged-build sanity check)
make tidy              # go mod tidy
make fmt               # gofmt -s -w .
make fmt-check         # Verify gofmt formatting without modifying files (mirrors CI)
make vet               # go vet (default + integration,rls,e2e build tags)
make lint              # golangci-lint run ./... twice — default and -tags=integration,rls,e2e (via go tool)
make mod-verify        # go mod verify
make vuln-check        # govulncheck ./cmd/... ./internal/...
make test              # unit + integration + rls in parallel (-j3, requires Docker)
make test-unit         # Unit tests only, no Docker required (unit tests live beside production code — no test/unit/ dir)
make test-integration  # ./test/integration/... -tags=integration (requires Docker: Postgres+Valkey testcontainers)
make test-rls          # ./test/rls/... -tags=rls (requires Docker)
make test-e2e          # ./test/e2e/... -tags=e2e (requires Docker)
make race              # All four suites with -race, in parallel (-j4)
make test-ci           # race + coverage per suite, merged via scripts/merge_coverage.py (used in CI)
make cover             # test-ci then `go tool cover -html`
make cover-func        # test-ci then `go tool cover -func`
make swag              # Regenerate docs/swagger/ from handler annotations
make swag-check        # CI drift gate — fails if `make swag` would change docs/swagger/
make docs-serve        # Run the service, print every doc URL (/, /swagger, /asyncapi.yaml)
make ci                # tidy + fmt-check + vet + lint + test-ci + build — mirrors CI end-to-end
make pin-base-images   # Fetch + pin Dockerfile base-image SHA digests, write .docker-digests
make clean             # Remove bin/, .coverage/, coverage artifacts
```

To run a single test:
```bash
go test ./internal/core/service/... -run TestReplaceDeptRoleMappings -v
go test ./test/rls/... -tags=rls -run TestRLS_NoGUCLeakageAcrossPooledConnection -v
```

**Coverage note:** CI enforces a statement-coverage gate of **≥ 95%** on the merged `coverage.out` (`.github/scripts/coverage-gate.sh`); actual merged coverage is ~97.7–97.8%. Ratchet the gate up over time, never down. `COVER_PKG_LIST` is computed dynamically via `go list ./internal/...`.

**Testcontainers note:** integration/RLS/e2e tests spin up real Postgres + Valkey (+ LocalStack SQS for e2e) via `testcontainers-go`. Docker must be running; `TESTCONTAINERS_RYUK_DISABLED=true` is set in CI.

**Tool directive note:** `golangci-lint`, `swag`, and `govulncheck` are declared as `tool` entries in `go.mod` and invoked via `go tool <name>` — no separate install needed.

## Architecture

Clean Architecture / ports & adapters — dependencies point inward; enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`).

```
iam-group-mapping/
├── api/
│   ├── asyncapi.yaml                  # AsyncAPI 3.0 spec — the ONE consumed event (TenantMembershipsPurged); explicitly documents that this service publishes zero events
│   └── embed.go                       # `//go:embed asyncapi.yaml` → AsyncAPISpec []byte — single embed point; GET /asyncapi(.yaml) serve this, not a disk read
├── cmd/group-mapping/
│   ├── main.go                        # composition root: shared logger, pgcommon.ConfigFromEnv()+Pool (migrations applied in-process), Valkey, CatalogClient, services, router, SQS consumer, hourly processed_events cleanup, graceful shutdown
│   ├── config.go                      # env-driven config (non-Postgres settings) + loadConfig() — fails fast if CATALOG_SERVICE_BASE_URL / SQS_QUEUE_URL are empty
│   ├── telemetry.go                   # OTel: gincommon.InitTracing for traces + propagator; own Prometheus-backed MeterProvider for metrics (gincommon doesn't provide one)
│   └── swagger_info.go                # swaggo @title/@description/@securityDefinitions annotations; entry point for `make swag`
├── internal/
│   ├── core/
│   │   ├── domain/                    # entities, enums, the reconcile algorithm, domain errors — zero internal imports
│   │   │   ├── mappings.go            # Base{ID,TenantID,RecordVersion,CreatedAt,UpdatedAt}; GroupDeptRoleMapping, GroupTenantRoleMapping, GroupDeptMapping (each with Validate()); DepartmentValidity; GroupResolution + NewGroupResolution() (guarantees non-nil empty slices)
│   │   │   ├── dept_role.go           # DeptRole enum: preparator | reviewer | approver
│   │   │   ├── tenant_role.go         # TenantRole enum: tenant_owner | tenant_admin | tender_admin | member; ValidateAssignableTenantRole rejects member
│   │   │   ├── reconcile.go           # Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T) — the generic full-replacement diff algorithm used by every PUT
│   │   │   └── errors.go              # Error{Code,Message}, NewError/CodeOf; sentinels ErrInvalidRole, ErrInvalidRequest, ErrDepartmentNotInCatalog, ErrCatalogUnavailable
│   │   ├── port/                      # interfaces required by the core — depends only on domain
│   │   │   ├── repository.go          # GroupDeptRoleRepository, GroupTenantRoleRepository, GroupDeptRepository — each: GetMappings, ReplaceMappings, ResolveGroups, DeleteTenantMappings
│   │   │   ├── cache.go                # Cache — GetDepartments/SetDepartments, GetMappings/SetMappings/InvalidateMappings, Ping
│   │   │   ├── catalog.go              # CatalogClient — ValidateDepartments, Ping
│   │   │   ├── idempotency.go          # IdempotencyStore — IsProcessed, MarkProcessed
│   │   │   ├── metrics.go              # MetricsRecorder — RecordCacheHit; CacheKeyDepartments/CacheKeyMappings consts
│   │   │   ├── service.go              # inbound ports: GroupMappingService (GM-1..GM-6 + ResolveGroups), TenantOffboardingService{HandleTenantOffboarded}
│   │   │   └── logger.go               # Logger (matches platform-gincommon's/platform-events' own Logger shape exactly — zero adapters); SlogStyleLogger wraps it for slog-style call sites, attaching OTel trace_id on *Context calls
│   │   └── service/                   # use cases — depends on domain, port, observability only
│   │       ├── group_mapping_service.go   # GroupMappingService: Replace*Mappings (validate → [catalog check for depts] → repo.ReplaceMappings → metrics → cache invalidate); ResolveGroups (GM-I1, always live, never cached)
│   │       └── offboarding_service.go     # OffboardingService.HandleTenantOffboarded — cascade delete across all three tables, three independent statements (not one transaction)
│   └── adapter/
│       ├── inbound/
│       │   ├── http/                  # Gin handlers, DTOs, middleware
│       │   │   ├── router.go              # NewRouter — RBAC (requireRoles), requireOwnTenant (GM-D9 fix), docs surface gating, maxBodySize, requireJSONContentType, 405 handling, 15s timeout
│       │   │   ├── handlers.go            # shared handlers struct, parseTenantID helper
│       │   │   ├── handler_dept_roles.go      # GM-1/GM-2
│       │   │   ├── handler_dept_mappings.go   # GM-3/GM-4
│       │   │   ├── handler_tenant_roles.go    # GM-5/GM-6
│       │   │   ├── handler_resolution.go      # GM-I1 — mTLS-only, no RBAC in-process
│       │   │   ├── handler_health.go          # Pinger interface; /healthz (always 200), /readyz (checks Postgres+Valkey+Catalog, 3s timeout, 503 if any fails)
│       │   │   ├── handler_docs.go            # landing page (/, /docs), raw AsyncAPI spec (/asyncapi.yaml)
│       │   │   ├── asyncapi_catalog.go        # renders /asyncapi browsable catalog (Published/Consumed sections) from the parsed embedded spec, sync.Once
│       │   │   ├── swagger_theme.go           # BCBP dark-theme CSS for Swagger UI
│       │   │   ├── swagger_initializer.go     # custom swagger-initializer.js
│       │   │   ├── dto.go                     # wire DTOs (DeptRoleMappingDTO, etc.)
│       │   │   └── errors.go                  # respondError — gincommon.ErrorResponse envelope writer
│       │   └── consumer/
│       │       ├── offboarding_consumer.go    # OffboardingConsumer (events.Handler) — reject wrong type → validate UUIDs → dedup check → dispatch → MarkProcessed
│       │       ├── options.go                 # Options (the consumer's options, incl. WithMaxReceiveCount(4) + DeadLetterHandler + GlueDecoder)
│       │       ├── glue_decoder.go            # GlueDecoder — decode-only events.Codec stripping the inbound Glue header
│       │       └── dedup.go                   # skipDuplicate (processed_events probe + duplicate metric) / ackUnknown (unwired event types: log + metric + MarkProcessed, so redelivery can't storm)
│       └── outbound/
│           ├── postgres/              # depends on port + domain only
│           │   ├── tenanttx.go            # withTenantTx — the ONLY sanctioned way to run tenant-scoped queries; binds app.tenant_id via pgcommon.WithGUCSet, writes via RunInTxWithRetryOpts (contended-write retry); wrapConnErr classifies connectivity/resource SQLSTATEs (+ a closed pool) into domain.ErrDBUnavailable (503), by structured *pgconn.PgError.Code, excluding query_canceled
│           │   ├── group_dept_role_repository.go
│           │   ├── group_tenant_role_repository.go
│           │   ├── group_dept_repository.go
│           │   ├── processed_events_repository.go   # IdempotencyStore impl — composite (event_id, consumer) PK, CleanupExpired/Prune (8-day retention, exact time.Duration precision via make_interval's secs arg)
│           │   ├── logger_adapter.go      # LoggerAdapter — port.Logger → pgcommon's pkg/domain.Logger (Config.Logger, migrate.Runner.Logger)
│           │   ├── otel_tracer.go         # NewOTelTracer(serviceName) — pgcommon.Config.Tracer impl, emits db.query spans against gincommon's global TracerProvider
│           │   ├── dsn.go                 # DSNFromEnv/MigrationDSNFromEnv/ApplyStatementTimeout — DSN assembly delegated to pgcommon.ConfigFromEnv(), PG_STATEMENT_TIMEOUT layered on afterward
│           │   ├── migrate.go             # //go:embed migrations/*.sql + RunMigrations — applied in-process at startup via pgmigrate.Runner
│           │   └── migrations/            # embedded SQL, single squashed migration (0001_init) — see database.md
│           ├── valkey/
│           │   ├── client.go              # NewClient(ClientConfig) — go-redis/v9
│           │   └── cache.go               # Cache impl — gm:departments (600s TTL), gm:mappings:{tenant}:local (120s TTL)
│           └── catalogclient/
│               └── client.go              # CatalogClient impl — HTTP to Catalog Service, cache-aside on gm:departments, W3C traceparent injection
│   └── observability/
│       └── metrics.go                 # Metrics struct — Prometheus collectors registered onto gincommon.MetricsRegisterer() (writes_total, resolution_calls_total, tenant_offboarding_cascade_total, cache_hit_ratio, unknown_event_acknowledged_total, processed_events_duplicates_total) + LogField* slog constants
├── docs/
│   ├── swagger/                       # generated by `make swag` — checked in
│   ├── architecture/
│   │   ├── README.md                  # index of mermaid diagrams
│   │   └── mermaid/                   # layer-model, package-dependencies, request-flow, reconcile-write-flow, event-consumer-flow, cache-strategy, rls-guc-flow, observability-stack (.mmd)
│   └── lld/iam-lld-group-mapping-jit-config-service.md   # the approved Low-Level Design document
├── scripts/                           # local dev + build tooling (no governance logic)
│   ├── init-localstack.sh             # provisions the SQS queue + DLQ in LocalStack for local dev
│   ├── merge_coverage.py              # merges unit/integration/rls coverage profiles
│   └── patch-swagger-extensions.py    # post-processes generated swagger.json/yaml
├── deploy/
│   ├── helm/group-mapping/            # Helm chart — no CronJob template (stateless HTTP API + in-process SQS consumer, one pod/binary)
│   ├── monitoring/                    # slo-rules.yml, app-alerts.yml, prometheus-adapter-rule.yaml
│   └── iam/                           # reference IAM policy — SQS consume-only on tenant-lifecycle-groupmap-q, no SNS/S3/KMS
├── test/
│   ├── rls/                           # RLS policy enforcement via testcontainers
│   ├── integration/                   # cross-layer (Postgres + Valkey via testcontainers)
│   ├── e2e/                           # full HTTP-stack request flows
│   └── testutil/                      # postgres.go, valkey.go — shared testcontainers helpers
├── Dockerfile  docker-compose.yml  Makefile  go.mod  .go-arch-lint.yml  .golangci.yml
├── ARCHITECTURE.md                    # detailed architecture documentation
└── README.md                          # onboarding + quick-start
```

### Shared library dependencies

```go
require (
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon  v1.3.0
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon   v1.3.0
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events     v1.4.0
)
```

- `platform-gincommon` — HTTP middleware (`ObservabilityMiddlewares`: panic recovery, request-id, OTel tracing, Prometheus `http_*` metrics, structured logging), RBAC/tenant-context extraction (`ProtectedMiddlewares`), `TimeoutMiddleware`, tracing SDK bootstrap (`InitTracing`), `MetricsRegisterer()`/`MetricsConstLabels()` (the shared Prometheus registerer business/events/pgcommon metrics register onto), the `ErrorResponse` envelope.
- `platform-pgcommon` — PostgreSQL pool (`pgx/v5`) built from `ConfigFromEnv()`, RLS GUC injection (`WithGUCSet`, `GUCSetFromContext`), `RunInTx`/`RunInTxWithRetryOpts` (contended-write retry, added v1.3.0), `IsConnectionException`/`IsInsufficientResources`/`IsPgError` (SQLSTATE classification, added v1.3.0), per-query OTel spans/metrics (`pgmetrics.InitWithRegisterer`, `Config.Tracer`), slow-query logging (`Config.Logger`, v1.2.0+'s public `pkg/domain.Logger`), and embedded-migration execution (`pkg/migrate.Runner`).
- `platform-events` — SQS consumer framework only (`events.NewSQSConsumer`, `events.Handler`, `events.Envelope[T]`), plus `events.InitWithRegisterer` to register its own consume-side Prometheus collectors onto gincommon's shared registerer. **No outbox usage** — this service never publishes.

No other `BCBP-SOLUTIONS-FZC-LLC` modules are imported. Notably **not a dependency:** anything Glue/Schema-Registry related — no registry client, no `GLUE_REGISTRY_*` config, because this service publishes nothing to SNS. Inbound Glue headers are stripped by the in-repo, registry-free `consumer.GlueDecoder`.

### Dependency rules (enforced in CI via `go-arch-lint`, `.go-arch-lint.yml`, `deepScan: false`)

- `domain` — `anyVendorDeps: true`; no internal imports at all.
- `port` — `mayDependOn: [domain]`.
- `service` — `mayDependOn: [domain, port, observability]`.
- `observability` — `anyVendorDeps: true`.
- `adapters_inbound` (`http`, `consumer`) — `mayDependOn: [service, port, domain, observability, docs_swagger, api]`.
- `adapters_outbound` (`postgres`, `valkey`, `catalogclient`) — `mayDependOn: [port, domain]`.
- `cmd` — `mayDependOn: [domain, port, service, observability, adapters_inbound, adapters_outbound, docs_swagger, api]`.

Nothing in `core/` may import `adapter/`. `api/` (the embedded AsyncAPI package) is declared as its own component (`anyVendorDeps: true`, no internal deps) so arch-lint doesn't flag the import in `asyncapi_catalog.go`/`handler_docs.go` that serves/renders the embedded spec.

## Key Files to Know

- **`cmd/group-mapping/main.go`** — composition root. Builds the one shared logger via `platform-gincommon/pkg/logger.NewLogger(cfg.Environment)` (Zap-backed; dev-console vs. production-JSON) and threads it into every layer — HTTP middleware, the SQS consumer, both services, `catalogclient` — with zero adapter code, since `internal/core/port.Logger` matches gincommon's and platform-events' own Logger shape exactly. Builds `pgcommon.Config` via `pgcommon.ConfigFromEnv()` (DATABASE_URL/PG_* — one DSN/pool-sizing implementation, matching `iam-user-profile`/`iam-org-membership`), then sets `GUCProvider`, `Logger` (`postgres.NewLoggerAdapter(logger)`, pgcommon v1.2.0+'s public `domain.Logger`), `Tracer`, and defaults `PGBouncerMode` to `true` when `PG_BOUNCER_MODE` is unset (the library's own default is `false`). Before opening the pool, calls `postgres.RunMigrations(baseCtx, postgres.MigrationDSNFromEnv(), logger)` — this service's own schema migration, embedded in the binary and applied in-process at startup via `platform-pgcommon/pkg/migrate.Runner`, replacing the external `golang-migrate` CLI step it previously required before every deploy. This ordering is required, not stylistic: the migration creates the `group_mapping_app` role from scratch, and `pgcommon.NewPool` eagerly `Ping()`s the pool it opens before returning, so opening the app pool first would fail on every genuinely fresh database. Calls `events.InitWithRegisterer(ginCfg.ServiceName, ginCfg.BuildVersion, gincommon.MetricsRegisterer())` alongside `pgmetrics.InitWithRegisterer(...)` (same three args) so `platform-events`' own consume-side Prometheus collectors (`events_consumed_total`, `sqs_receive_errors_total`, etc.) and pgcommon's query/pool collectors register onto the same registerer `gincommon.ObservabilityMiddlewares` already initialized — one `/metrics` scrape serves HTTP + business + events + pg collectors together. `setupTelemetry` (`telemetry.go`) must run first so that registerer exists before these two calls. Wires Valkey, `catalogclient.NewClient`, the four Postgres repositories, both services, the router, and `events.NewSQSConsumer(..., consumeradapter.Options(...)...)` — `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(DeadLetterHandler)`, `WithConsumerCodec(GlueDecoder{})` (see `internal/adapter/inbound/consumer/options.go`) — the dead-letter handler is observability-only (always returns a non-nil error; SQS's own redrive policy performs the actual DLQ move). Runs HTTP server, metrics server, SQS consumer, and hourly `runProcessedEventsCleanup` under an `errgroup`; shutdown order is HTTP+metrics shutdown → SQS `Stop()` → `telemetry.Shutdown` (flushes the Zap logger and the TracerProvider via `gincommon.Shutdown`).
- **`cmd/group-mapping/config.go`** — fails fast if `CATALOG_SERVICE_BASE_URL` or `SQS_QUEUE_URL` are empty. Postgres settings (`DATABASE_URL`/`PG_*`/`PGBouncerMode`) are no longer part of this struct — they're read directly by `pgcommon.ConfigFromEnv()` in `main.go` (see `internal/adapter/outbound/postgres/dsn.go`).
- **`internal/adapter/outbound/postgres/{logger_adapter,dsn,migrate}.go`** — the pgcommon integration surface added to match `iam-user-profile`/`iam-org-membership`: `LoggerAdapter` (port.Logger → pgcommon's `domain.Logger`), `DSNFromEnv`/`MigrationDSNFromEnv`/`ApplyStatementTimeout` (layers `PG_STATEMENT_TIMEOUT` onto a `PG_*`-assembled DSN, picking `?` vs `&` based on whether the DSN already carries a query string — ignored when `DATABASE_URL` is set verbatim), and `RunMigrations` (embeds `migrations/*.sql`, applies via `pgmigrate.Runner` — tracking table `pgcommon_migrations`, never `schema_migrations`). `test/testutil/postgres.go` calls the same `RunMigrations` against its testcontainer, so tests and production share one migration-application code path.
- **`internal/core/domain/reconcile.go`** — `Reconcile[T any]` is the single generic diff algorithm behind every `PUT`. It only computes insert/delete by key equality — see `flows-and-concurrency.md` for the important caveat about same-key/changed-value rows (role_code changes) that it does *not* catch on its own.
- **`internal/core/service/group_mapping_service.go`** — `GroupMappingService`. `ReplaceDeptMappings` (GM-4) is the only write path that calls out to the Catalog Service (`validateDepartments`) before touching the repository. `ResolveGroups` (GM-I1) always calls `loadFullSnapshot` (three repos fetched concurrently via `errgroup`) and never touches the cache — this is a deliberate, documented invariant (GM-D3), not an oversight.
- **`internal/core/service/offboarding_service.go`** — `HandleTenantOffboarded` deletes from all three mapping tables in three **independent**, individually-idempotent statements — not one shared transaction. Safe under partial-failure retry because each `DELETE ... WHERE tenant_id = $1` is a no-op on rows already gone.
- **`internal/adapter/inbound/http/router.go`** — `requireOwnTenant()` (GM-D9 fix) rejects with 403 unless the gateway-verified tenant ID equals the `:id` path parameter — added specifically because RLS alone doesn't stop a `tenant_admin` of tenant A from naming tenant B's UUID in the URL. `DocsConfig.active()` gates the docs surface; docs are always on outside production, off by default in production (`DOCS_ENABLED=true` to enable), optionally gated behind `DOCS_AUTH_TOKEN`.
- **`internal/adapter/outbound/postgres/tenanttx.go`** — `withTenantTx(ctx, pool, tenantID, fn)` is the *only* sanctioned way any repository runs a tenant-scoped statement; it binds `app.tenant_id` transaction-locally via `pgcommon.WithGUCSet`, then writes through `pgcommon.RunInTxWithRetryOpts` (retries deadlock/serialization-failure SQLSTATEs with backoff+jitter). `wrapConnErr` remaps connectivity/resource SQLSTATEs (classes 08/53 via pgcommon's `IsConnectionException`/`IsInsufficientResources`, classes 57/58 via a local check on the structured `*pgconn.PgError.Code` — explicitly excluding `query_canceled`, a `PG_STATEMENT_TIMEOUT` cancellation, not an outage) plus a closed pool to `domain.ErrDBUnavailable` (`503 db_unavailable`); everything else, including a plain business error, passes through unchanged.
- **`internal/adapter/outbound/postgres/otel_tracer.go`** — `NewOTelTracer(serviceName)` implements `pgcommon.Config.Tracer`, wired in `main.go` (`pgCfg.Tracer = postgres.NewOTelTracer(ginCfg.ServiceName)`), emitting `db.query` spans against gincommon's global `TracerProvider` — no separate tracer instance.
- **`internal/adapter/outbound/postgres/{group_dept_role,group_tenant_role,group_dept}_repository.go`** — each `ReplaceMappings` takes a `SELECT ... FOR UPDATE` lock on the tenant's current rows (the concurrency-control mechanism for concurrent PUTs), calls `domain.Reconcile`, bulk `DELETE ... WHERE id = ANY($1::uuid[])`, and (dept-role/tenant-role only) an extra `UPDATE ... SET role_code = ...` pass for retained-but-changed rows — the fix for a real silently-dropped-role-code bug (see CHANGELOG).
- **`internal/adapter/outbound/postgres/processed_events_repository.go`** — `IdempotencyStore` impl backing the offboarding consumer. Composite PK `(event_id, consumer)`, `consumerName = "offboarding_consumer"` hardcoded. Does **not** use `withTenantTx` — this table has no RLS policy. `CleanupExpired`/`Prune` take `retention time.Duration` straight through to `make_interval(secs => $1)`, honoring sub-day precision exactly rather than flooring to whole days.
- **`internal/adapter/inbound/consumer/{options,glue_decoder}.go`** — `Options(concurrency, logger)` is the exact option set `main.go` builds the consumer with: `WithMaxReceiveCount(4)` + `WithDeadLetterHandler(DeadLetterHandler)` (fires on the 5th delivery, just before SQS's redrive — at `5` it never fired) and `WithConsumerCodec(GlueDecoder{})` (Core publishes `TenantMembershipsPurged` Glue-encoded; without the decoder platform-events fails decode before `Handle`). Covered against real SQS by `test/integration/consumer_floci_test.go`.
- **`internal/adapter/inbound/consumer/{offboarding_consumer,dedup}.go`** — `Handle`: rejects an unwired event type via `ackUnknown` (`dedup.go`) — logs, increments `group_mapping_unknown_event_acknowledged_total`, and `MarkProcessed`s it too, so a redelivered unknown type can't storm the consumer forever — validates `id`/`tenant_id` as UUIDs, checks for a duplicate via `skipDuplicate` (increments `group_mapping_processed_events_duplicates_total` on a hit) before the cascade, calls `MarkProcessed` only after the cascade returns nil (so a crash mid-cascade safely reprocesses on redelivery).
- **`internal/adapter/outbound/catalogclient/client.go`** — GM-4's only outbound HTTP dependency. Cache-aside on `gm:departments` (600s TTL); fails closed both ways — cold cache + unreachable catalog → `503 catalog_service_unavailable`; reachable but unknown/inactive department → `422 department_not_in_catalog`.
- **`api/asyncapi.yaml`** / **`api/embed.go`** — the AsyncAPI 3.0 contract for the one event this service *consumes* (`TenantMembershipsPurged`), plus an explicit statement that it publishes zero events. `embed.go` is the single embed point (a prior hand-synced duplicate copy was retired — see CHANGELOG).
- **`internal/observability/metrics.go`** — custom OTel instruments: `group_mapping_writes_total{mapping_type,result}`, `group_mapping_resolution_calls_total{result}`, `group_mapping_tenant_offboarding_cascade_total{result}`, `group_mapping_cache_hit_ratio{key}` (observable gauge).
- **`docs/swagger/`** — generated API spec (checked in); regenerate with `make swag`.
- **`test/testutil/postgres.go`** — testcontainers Postgres fixture; returns both an admin DSN (superuser) and an app DSN (`group_mapping_app`, the real `NOBYPASSRLS` runtime role) so RLS tests exercise the actual restricted role, not a superuser.

## See Also

Detailed reference docs in `.claude/`:
- [Database Schema](database.md) — tables, RLS, pool config, migrations, triggers
- [API, Caching & Events](api-and-events.md) — endpoints, cache keys, the one consumed event, AsyncAPI contract
- [Request Flows & Concurrency](flows-and-concurrency.md) — reconcile algorithm, write flows, department validation, JIT resolution, offboarding cascade
- [Operations](operations.md) — security, observability, configuration, CI/CD
- [Development Guide](development-guide.md) — design decisions, extending, workflow, troubleshooting, error codes

Supplementary docs in the repo root:
- **`README.md`** — onboarding, prerequisites, quick-start, local dev setup, API overview
- **`ARCHITECTURE.md`** — detailed architecture narrative (layers, flows, RLS, observability, threat model)
- **`docs/lld/iam-lld-group-mapping-jit-config-service.md`** — the approved Low-Level Design document
