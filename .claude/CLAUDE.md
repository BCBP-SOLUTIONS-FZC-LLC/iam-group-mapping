# CLAUDE.md

This file provides guidance to Claude Code when working with the **Group Mapping & JIT Config Service** (`iam-group-mapping`, module `github.com/bcbp/group-mapping-jit-config`), a Go microservice in the IAM subsystem.

## What This Repo Is

`iam-group-mapping` is the **system of record** for three small tenant-scoped Postgres tables — `group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings` — that map an IdP (Keycloak) group name to a department/role for a tenant. It answers exactly one question: **"given these IdP group names, what departments/roles do they map to for this tenant?"**

**Key responsibilities:**
- Six tenant-admin `GET`/`PUT` endpoints (GM-1..GM-6) — every `PUT` is a **full-replacement reconcile**: the request body is the complete desired state, and the service computes the minimal insert/delete/update diff.
- One internal, mTLS-only JIT resolution endpoint (GM-I1) — called by other services at login/token-issuance time to resolve a caller's groups into mappings. Served **only** on its own listener, `INTERNAL_HTTP_PORT` (default 8081); `HTTP_PORT` never routes `/internal/*`. Deliberately never cached.
- Consumes exactly one event (`TenantMembershipsPurged`) to cascade-delete a tenant's mappings when it leaves the platform.

**Does NOT own:** group *membership* itself (some other service does), authorization decisions (this service only reports what a group maps to; the caller applies it), department data (Catalog Service owns that — this service only validates IDs against it).

**Publishes zero events.** There is no outbox table and no SNS/EventBridge producer anywhere in this codebase — this is a deliberate, documented design choice (see `api/asyncapi.yaml`'s top-level description), not an oversight. Do not add one without updating that doc and the AsyncAPI `published` tag.

## Common Commands

```bash
make setup             # Copy .env.example -> .env, install .githooks/pre-commit (run once before anything else)
make docker-up         # Start PostgreSQL + Valkey + floci + floci-ui (Docker required)
make docker-down       # Stop containers
make compose-up        # Full stack incl. the service itself, built fresh
make compose-down      # Full stack down, drops volumes too
make run               # Kill anything on HTTP_PORT, source .env, run the service (HTTP_PORT: 8080 default, 8085 in .env.example; GM-I1 on INTERNAL_HTTP_PORT 8081)
                        #   (migrations run in-process at startup — no separate migrate step)
make build             # CGO_ENABLED=0 build to bin/group-mapping (+ tagged-build sanity check)
make tidy              # go mod tidy
make fmt               # gofmt -s -w .
make fmt-check         # Verify gofmt formatting without modifying files (mirrors CI)
make vet               # go vet (default + integration,rls,e2e build tags)
make lint              # golangci-lint run ./... twice — default and -tags=integration,rls,e2e (via go tool)
make arch-lint         # go-arch-lint Clean Architecture check (.github/scripts/arch-lint.sh, .go-arch-lint.yml)
make mod-verify        # go mod verify
make vuln-check        # go tool govulncheck ./cmd/... ./internal/...
make test              # unit + integration + rls in parallel (-j3, requires Docker)
make test-unit         # Unit tests only, no Docker required (unit tests live beside production code — no test/unit/ dir)
make test-integration  # ./test/integration/... -tags=integration (requires Docker: Postgres+Valkey testcontainers)
make test-rls          # ./test/rls/... -tags=rls (requires Docker)
make test-e2e          # ./test/e2e/... -tags=e2e (requires Docker)
make test-smoke        # CI-only image gate: size <=200MB + startup checks (.github/scripts/smoke-tests.sh; needs a local image tagged group-mapping-ci-test)
make race              # All four suites with -race, in parallel (-j4)
make test-ci           # unit + integration + rls with -race + coverage, merged into coverage.out via scripts/merge_coverage.py (used in CI; e2e is separate)
make cover             # test-ci then `go tool cover -html`
make cover-func        # test-ci then `go tool cover -func`
make swag              # Regenerate docs/swagger/ from handler annotations
make swag-check        # CI drift gate — fails if `make swag` would change docs/swagger/
make metrics-check     # observability-standard gate: check-metrics-standard.py (inventory vs registry mirror, every rule/dashboard/HPA reference) + render-metric-registry.py --check (metric-registry.md drift)
make metrics-lint      # platform-gincommon metricslint: check a real /metrics scrape + refs over deploy/ docs/ (CI: validate-quality.yml)
make metrics-inventory # regenerate docs/observability/metric-registry.md (after any inventory, registry-mirror or rule change)
make schema-pull       # docker pull the schema-gov image (SCHEMA_GOV_IMAGE)
make extract-schemas   # schema-gov (Docker): api/asyncapi.yaml *Payload → internal/adapter/inbound/consumer/schemas/*.json (never hand-edit those)
make schema-validate   # extract + schema-gov validate; fails on extract drift
make docs-serve        # Run the service, print every doc URL (/, /swagger, /asyncapi.yaml)
make ci                # tidy + fmt-check + vet + lint + arch-lint + test-ci + build — the core of CI, NOT all of it: CI also runs e2e, the coverage gate, vuln-check, swag-check, and the chart gate (.github/scripts/validate-chart.sh)
make pin-base-images   # Fetch + pin Dockerfile base-image SHA digests, write .docker-digests
make clean             # Remove bin/, .coverage/, coverage artifacts
```

To run a single test:
```bash
go test ./internal/core/service/... -run TestReplaceDeptRoleMappings -v
go test ./test/rls/... -tags=rls -run TestRLS_NoGUCLeakageAcrossPooledConnection -v
```

**Coverage note:** CI enforces a statement-coverage gate of **≥ 98%** on the merged `coverage.out` (`.github/scripts/coverage-gate.sh`; `validate-test.yml` and `ci.yml` pass `COVERAGE_THRESHOLD: '98'`); merged coverage is ~99.8%. A new branch needs a test: DB error paths are covered by fault injection in `test/integration/db_fault_test.go` (a throwaway database per fault: revoked grants, altered column types, triggers). Ratchet the gate up over time, never down. `COVER_PKG_LIST` is computed dynamically via `go list ./internal/...`.

**Testcontainers note:** integration/RLS/e2e tests spin up real Postgres + Valkey (+ floci SQS for the consumer integration test) via `testcontainers-go`. Docker must be running; `TESTCONTAINERS_RYUK_DISABLED=true` is set in CI.

**Tool directive note:** `golangci-lint`, `swag`, and `govulncheck` are declared as `tool` entries in `go.mod` and invoked via `go tool <name>` — no separate install needed.

## Architecture

Clean Architecture / ports & adapters — dependencies point inward; enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`).

```
iam-group-mapping/
├── api/
│   ├── asyncapi.yaml                  # AsyncAPI 3.0 spec — the ONE consumed event (TenantMembershipsPurged); explicitly documents that this service publishes zero events
│   └── embed.go                       # `//go:embed asyncapi.yaml` → AsyncAPISpec []byte — single embed point; GET /asyncapi(.yaml) serve this, not a disk read
├── cmd/group-mapping/
│   ├── main.go                        # composition root: shared logger, MIGRATE_ONLY short-circuit, pgcommon.ConfigFromEnv()+Pool (migrations in-process unless RUN_MIGRATIONS=false), Valkey, CatalogClient, services, router (HTTP_PORT + INTERNAL_HTTP_PORT listeners), SQS consumer, processed_events cleanup (startup sweep after ≤1m jitter, then hourly), graceful shutdown
│   ├── config.go                      # env-driven config + loadConfig() — joins every validation error; see Key Files
│   ├── readiness.go                   # dbReadiness — /readyz's Postgres Pinger over pgcommon's Pool.Health: a saturated pool whose server answered within 10s is ready without a ping; otherwise pinged; every result but that Saturated&&Healthy shortcut sets iam_group_mapping_db_up
│   ├── telemetry.go                   # gincommon.InitTracingWithConfig (TracerProvider + OTLP + propagator, same identity as metrics), ObservabilityMiddlewares (metrics init), initMetrics (business + events.InitMetrics + pgmetrics.InitWithIdentity, before NewPool); returns an observability.Tracer
│   └── swagger_info.go                # swaggo @title/@description/@securityDefinitions annotations; entry point for `make swag`
├── internal/
│   ├── core/
│   │   ├── domain/                    # entities, enums, the reconcile algorithm, domain errors — zero internal imports
│   │   │   ├── mappings.go            # Base{ID,TenantID,RecordVersion,CreatedAt,UpdatedAt}; GroupDeptRoleMapping, GroupTenantRoleMapping, GroupDeptMapping (each with Validate()); DepartmentValidity; GroupResolution + NewGroupResolution() (guarantees non-nil empty slices); NormalizeGroupName (trim + NFC) and GroupKey (NFC + Unicode case folding via golang.org/x/text/cases — the single case-folding authority)
│   │   │   ├── authorization.go       # Actor, CanManageOwnerMappings, CheckOwnerMappingsUnchanged (GM-5 ownership rule; compares tenant_owner names exactly), ReconcileSummary
│   │   │   ├── dept_role.go           # DeptRole enum: preparator | reviewer | approver
│   │   │   ├── tenant_role.go         # TenantRole enum: tenant_owner | tenant_admin | tender_admin | member; ValidateAssignableTenantRole rejects member
│   │   │   ├── reconcile.go           # Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T) — the generic full-replacement diff algorithm used by every PUT
│   │   │   └── errors.go              # Error{Code,Message}, NewError/CodeOf; codes incl. mapping_conflict (409), role_assignment_forbidden (403), db_unavailable (503); sentinels ErrInvalidRole, ErrInvalidRequest, ErrDepartmentNotInCatalog, ErrCatalogUnavailable
│   │   ├── port/                      # interfaces required by the core — depends only on domain
│   │   │   ├── repository.go          # GroupDeptRoleRepository, GroupTenantRoleRepository, GroupDeptRepository — each: GetMappings, ReplaceMappings, ResolveGroups, DeleteTenantMappings; GroupResolver (GM-I1: all three tables in one tenant tx)
│   │   │   ├── cache.go                # Cache — GetDepartments/SetDepartments, GetMappings/SetMappings/InvalidateMappings, Ping
│   │   │   ├── catalog.go              # CatalogClient — ValidateDepartments, Ping
│   │   │   ├── metrics.go              # MetricsRecorder — RecordCacheHit; CacheKeyDepartments/CacheKeyMappings consts
│   │   │   ├── service.go              # inbound ports: GroupMappingService (GM-1..GM-6 + ResolveGroups), TenantOffboardingService{HandleTenantOffboarded}
│   │   │   └── logger.go               # Logger interface only (matches platform-gincommon\'s/platform-events\' Logger shape exactly — zero adapters)
│   │   └── service/                   # use cases — depends on domain, port, observability only
│   │       ├── group_mapping_service.go   # GroupMappingService: Replace*Mappings (validate → [catalog check for depts] → repo.ReplaceMappings → metrics → detached cache invalidate); ResolveGroups (GM-I1 via port.GroupResolver, always live, never cached)
│   │       └── offboarding_service.go     # OffboardingService.HandleTenantOffboarded — cascade delete across all three tables, three independent statements (not one transaction)
│   └── adapter/
│       ├── inbound/
│       │   ├── http/                  # Gin handlers, DTOs, middleware
│       │   │   ├── router.go              # NewRouter → *Router with two engines: Handler() (HTTP_PORT: GM-1..6, healthz/readyz, docs) and InternalHandler() (INTERNAL_HTTP_PORT: GM-I1 only); RBAC (requireRoles), requireOwnTenant (GM-D9 fix), docs surface gating, maxBodySize, requireJSONContentType, 405 handling, 15s timeout (gincommon Config.RequestTimeout), requestIDToContext (x-request-id → context for catalogclient)
│       │   │   ├── handlers.go            # shared handlers struct, parseTenantID helper
│       │   │   ├── handler_dept_roles.go      # GM-1/GM-2
│       │   │   ├── handler_dept_mappings.go   # GM-3/GM-4
│       │   │   ├── handler_tenant_roles.go    # GM-5/GM-6
│       │   │   ├── handler_resolution.go      # GM-I1 — mTLS-only, no RBAC in-process, internal engine only
│       │   │   ├── handler_health.go          # Pinger interface; /healthz (always 200), /readyz (503 only if Postgres fails; Valkey/Catalog "degraded", cached 30s; concurrent, 2s budget)
│       │   │   ├── handler_docs.go            # landing page (/, /docs), raw AsyncAPI spec (/asyncapi.yaml)
│       │   │   ├── asyncapi_catalog.go        # renders /asyncapi browsable catalog (Published/Consumed sections) from the parsed embedded spec, sync.Once
│       │   │   ├── swagger_theme.go           # BCBP dark-theme CSS for Swagger UI
│       │   │   ├── swagger_initializer.go     # custom swagger-initializer.js
│       │   │   ├── dto.go                     # wire DTOs — mappings required,max=500; groups required,max=1000; names trimmed; case-insensitive dup checks (domain.GroupKey)
│       │   │   └── errors.go                  # respondError — gincommon.ErrorResponse envelope writer; respondDomainError (client cancel → 499 client_closed_request, debug log)
│       │   └── consumer/
│       │       ├── offboarding_consumer.go    # OffboardingConsumer — Handle: reject wrong type → validate UUIDs → refuse envelopes older than 8 days (maxEventAge) → cascade; permanent-reject sentinels ErrMalformedEnvelope/ErrPayloadMismatch/ErrStalePurge
│       │       ├── pipeline.go                # Pipeline(ctx, PipelineConfig) (events.Handler, error) — DLQ routing → rejectMalformed → validateConsumed (ErrSchemaViolation) → inbox dedup → Handle; startup ResolveDLQ (missing/malformed RedrivePolicy fails startup)
│       │       ├── dlq.go                     # dlqReason + routeRejectsToDLQ — permanent rejects forwarded on first delivery via platform-events' DLQPublisher (RedrivePolicy DLQ, resolved at startup) as the ORIGINAL SQS message (raw body + attributes), DLQReason attr; decoded envelope with dataschema cleared only as fallback
│       │       ├── schema_validator.go        # SchemaValidator (Validate + ErrNoSchema) over the embedded schemas/*.json — no Glue calls
│       │       ├── schemas/                   # generated by `make extract-schemas` from api/asyncapi.yaml — checked in, never hand-edited
│       │       └── options.go                 # Options(Settings, logger, metrics) — WithConcurrency + WithMaxReceiveCount(4) + DeadLetterHandler + GlueDecodeCodec + WithDLQForwarding + visibility/handler/drain timeouts
│       └── outbound/
│           ├── postgres/              # depends on port + domain only
│           │   ├── tenanttx.go            # withTenantTx — the ONLY sanctioned way to run tenant-scoped queries; binds app.tenant_id via pgcommon.WithGUCSet, runs RunInTxWithRetryOpts (pgcommon applies the per-tx statement/lock timeouts); withPool (no GUC; VerifyRuntime); lockTenantTable (per-tenant advisory lock; its own 55P03 → mapping_conflict 409); wrapConnErr (all pgcommon.Is*): 57014/deadline first → request_timeout (503), then 23505 + retry-exhausted 40P01/40001 → mapping_conflict (409), classes 08/53/57/58 + any other 55P03 + a closed pool (IsPoolClosed) → db_unavailable (503)
│           │   ├── group_dept_role_repository.go
│           │   ├── group_tenant_role_repository.go
│           │   ├── group_dept_repository.go
│           │   ├── group_resolution_repository.go   # GroupResolutionRepository (port.GroupResolver) — GM-I1's three lookups in ONE withTenantTx on one connection
│           │   ├── startup_check.go       # VerifyRuntime — main refuses to start on a SUPERUSER/BYPASSRLS role or membership, a role owning a mapping table, RLS not enabled+forced / tenant_isolation policy missing, or a table (resolved via to_regclass) missing or lacking group_key
│           │   ├── logger_adapter.go      # LoggerAdapter — port.Logger → pgcommon's pkg/domain.Logger (Config.Logger, migrate.Runner.Logger)
│           │   ├── migrate.go             # //go:embed migrations/*.sql + RunMigrations — applied via pgmigrate.Runner (Helm Job with MIGRATE_ONLY, or at startup)
│           │   └── migrations/            # embedded SQL: single pre-deploy migration (0001_init: group_key columns + uq_*_group_key* indexes, group_mapping_app NOLOGIN/no password) — see database.md
│           ├── valkey/
│           │   ├── client.go              # NewClient(ClientConfig) — go-redis/v9
│           │   └── cache.go               # Cache impl — gm:departments (600s TTL), gm:mappings:{tenant}:local (120s TTL, SET NX; invalidation = 15s __invalidated__ fence)
│           └── catalogclient/
│               └── client.go              # CatalogClient impl — HTTP to Catalog Service, cache-aside on gm:departments, singleflight, 8 MiB cap, refetch-once on cached rejection; forwards traceparent + x-request-id; Ping reuses the refresh path (fetch within 10 min → no I/O; any non-200 unhealthy)
│   └── observability/
│       ├── metrics.go                 # Metrics struct — the ten Tier 3 iam_group_mapping_* collectors only (writes_total, resolution_calls_total, tenant_offboarding_cascade_total, cache_requests_total, cache_hit_ratio, cache_invalidation_failures_total, unknown_event_acknowledged_total, db_up, dead_lettered_messages_total, request_timeouts_total), built by gincommon.NewCounterVec/NewGaugeVec on gincommon.MetricsRegisterer() — every platform_* family is a library's; Domain/ServiceName consts, NormalizeEnvironment/MetricsEnvironment (dev|test|staging|prod), InitForTest, MetricsHandler; LogField* constants
│       ├── logging.go                 # FallbackLogger (gincommon NewLogger on the normalized ENVIRONMENT), ReportFatal, SlogStyleLogger (slog-style key/value wrapper over port.Logger)
│       ├── requestid.go               # WithRequestID / RequestIDFromContext / InjectRequestID — x-request-id carried in context.Context for outbound calls (catalogclient)
│       └── tracing.go                 # Tracer/Span aliases + NewTracer, NoopTracer, TraceID, RecordSpanError, InjectTraceContext, NewPgTracer — thin forwards to gincommon
├── docs/
│   ├── swagger/                       # generated by `make swag` — checked in
│   ├── architecture/
│   │   ├── README.md                  # index of mermaid diagrams
│   │   └── mermaid/                   # layer-model, package-dependencies, request-flow, reconcile-write-flow, event-consumer-flow, cache-strategy, rls-guc-flow, observability-stack (.mmd)
│   ├── observability/                 # Enterprise Platform Observability Standard, laid out like platform-gincommon's docs/observability/
│   │   ├── README.md                  # tiers, identity, library metrics, CI enforcement, governance, SLOs, HPA
│   │   ├── metric-registry.md         # GENERATED (`make metrics-inventory`) from metrics-inventory.yaml + metrics-registry.yaml + flat rules — never hand-edit; `make metrics-check` fails on drift
│   │   ├── migration.md               # removed pre-standard names → replacements (no compatibility period)
│   │   └── runbooks.md                # one section per alert — every runbook_url points here (validate-chart.sh checks the anchors)
│   ├── runbooks.md                    # operational procedures not tied to an alert (deploy/rollback, startup refusals, stale purges, backup)
│   └── lld/iam-lld-group-mapping-jit-config-service.md   # the approved Low-Level Design document
├── scripts/                           # local dev + build tooling (no governance logic)
│   ├── init-floci.sh                  # floci ready-hook — provisions the SQS queue + DLQ for local dev
│   ├── merge_coverage.py              # merges unit/integration/rls coverage profiles
│   └── patch-swagger-extensions.py    # post-processes generated swagger.json/yaml
├── deploy/
│   ├── helm/group-mapping/            # Helm chart — pre-install/pre-upgrade migration Job (MIGRATE_ONLY), Istio mesh.yaml (required under strictProduction unless mesh.acknowledgeNoMesh), NetworkPolicy split by port (httpPort vs internalPort), ingress paths must start /api/; no CronJob (HTTP API + in-process SQS consumer, one pod/binary)
│   ├── local/postgres-init/           # 01-app-role.sql — docker-compose initdb script pre-creating group_mapping_app LOGIN with the dev password (the migration creates it NOLOGIN, no password)
│   ├── monitoring/                    # metrics-inventory.yaml (the metric contract) + metrics-registry.yaml (registry mirror); slo-rules.yml, app-alerts.yml (flat copies of the chart's PrometheusRule; incl. GroupMappingNotReady, GroupMappingDatabaseDown), tests/ (promtool), prometheus-adapter-rule.yaml, alertmanager/routing.example.yaml (one pageable severity `page` + inhibit rules)
│   └── iam/                           # reference IAM policy — SQS consume-only on tenant-lifecycle-groupmap-q (optional CMK kms:Decrypt); queue-policy.json — the queue resource policy: only Core's SNS topic may send, only this role (+ break-glass) may consume
├── test/
│   ├── rls/                           # RLS policy enforcement via testcontainers; repository_path_test.go drives the real withTenantTx path + DELETE policy
│   ├── integration/                   # cross-layer (Postgres + Valkey via testcontainers, floci for SQS); hardening_test.go covers lock serialization, case-insensitive unique indexes, 409 mapping, lock_timeout, cache fence; readiness_fixes_test.go covers closed-pool 503, non-ASCII case folding, BYPASSRLS-role refusal; db_fault_test.go injects DB faults in throwaway databases; consumer_{floci,dlq_floci,queue_depth_floci}_test.go run the real consumer options against SQS (Glue decode, DLQ forwarding, platform_queue_depth/platform_dlq_depth)
│   ├── e2e/                           # full HTTP-stack request flows
│   └── testutil/                      # postgres.go, valkey.go — shared testcontainers helpers
├── .github/workflows/                 # ci.yml, release.yml (validate → build → docker → deploy-gate → promote → release), validate-*.yml, changelog-check.yml, scheduled-security.yml (nightly govulncheck + Trivy)
├── Dockerfile  docker-compose.yml  Makefile  go.mod  .go-arch-lint.yml  .golangci.yml
├── ARCHITECTURE.md                    # detailed architecture documentation
└── README.md                          # onboarding + quick-start
```

### Shared library dependencies

```go
require (
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon  v1.5.0
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2   v2.0.0
    github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2     v2.0.0
)
```

- `platform-gincommon` — HTTP middleware (`ObservabilityMiddlewares`: panic recovery, request-id, OTel tracing, Prometheus `platform_http_*` + `platform_build_info` metrics, structured logging, and the request timeout via `Config.RequestTimeout`), RBAC/tenant-context extraction (`ProtectedMiddlewares`, given the logger for its 401/400 audit entries), tracing SDK bootstrap (`InitTracingWithConfig`), the logger (`pkg/logger`), `MetricsRegisterer()` (the shared Prometheus registerer business/events/pgcommon metrics register onto) and `MetricsHandler()`, the `ErrorResponse` envelope.
- `platform-pgcommon` — PostgreSQL pool (`pgx/v5` underneath) built from `ConfigFromEnv()`, RLS GUC injection (`WithGUCSet`, `GUCSetFromContext`), `RunInTx`/`RunInTxWithRetryOpts` (contended-write retry), the `Is*` SQLSTATE/pool-error classifiers, `Pool.Health` (readiness), per-query OTel spans (`Config.Tracer`) and `platform_db_*` metrics (`pgmetrics.InitWithIdentity`), slow-query logging (`Config.Logger`, the public `pkg/domain.Logger`), and embedded-migration execution (`pkg/migrate.Runner`). Imported as `platform-pgcommon/v2/pkg/...`.
- `platform-events` — SQS consumer framework (`events.NewSQSConsumer`, `events.Handler`, `events.Envelope[T]`, `events.GlueDecodeCodec`), DLQ forwarding (`events.NewSQSDLQPublisher`, `events.WithDLQForwarding`), the inbox dedup ledger (`pkg/inbox`), plus `events.InitMetrics` to register its own consume-side Prometheus collectors onto gincommon's shared registerer. Imported as `platform-events/v2/pkg/...`. **No outbox usage** — this service never publishes.

No `replace` directives. golangci `depguard` rule `platform-libraries-current-major` bans the pre-`/v2` import paths of platform-events and platform-pgcommon.

No other `BCBP-SOLUTIONS-FZC-LLC` modules are imported. Notably **not a dependency:** anything Glue/Schema-Registry related — no registry client, no `GLUE_REGISTRY_*` config, because this service publishes nothing to SNS. Inbound Glue headers are stripped by the in-repo, registry-free `events.GlueDecodeCodec` (platform-events).

### Dependency rules (enforced in CI via `go-arch-lint`, `.go-arch-lint.yml`, `deepScan: false`)

- `domain` — `anyVendorDeps: true`; no internal imports at all.
- `port` — `mayDependOn: [domain]`.
- `service` — `mayDependOn: [domain, port, observability]`.
- `observability` — `anyVendorDeps: true`.
- `adapters_inbound` (`http`, `consumer`) — `mayDependOn: [service, port, domain, observability, docs_swagger, api]`.
- `adapters_outbound` (`postgres`, `valkey`, `catalogclient`) — `mayDependOn: [port, domain, observability]`.
- `cmd` — `mayDependOn: [domain, port, service, observability, adapters_inbound, adapters_outbound, docs_swagger, api]`.

Nothing in `core/` may import `adapter/`. `api/` (the embedded AsyncAPI package) is declared as its own component (`anyVendorDeps: true`, no internal deps) so arch-lint doesn't flag the import in `asyncapi_catalog.go`/`handler_docs.go` that serves/renders the embedded spec.

## Events: through platform-events only

Every event, dedup record and (should the service ever publish) outbox entry goes through platform-events (`platform-events/v2` v2.0.0).

- **Consume:** `events.NewSQSConsumer` with `consumeradapter.Options(...)` (retry, dead-letter handler, `events.GlueDecodeCodec` for Glue-encoded payloads, `WithDLQForwarding`, visibility/handler/drain timeouts), and `OffboardingConsumer.Pipeline` as the handler.
- **Dead-letter forwarding:** `events.DLQPublisher` (`events.NewSQSDLQPublisher`). Permanent rejects go to the queue's RedrivePolicy DLQ on first delivery (`Pipeline`); `WithDLQForwarding` makes platform-events forward a body that is not a valid envelope and the 5th/last delivery. A missing or malformed RedrivePolicy fails startup. Tests use `mock.DLQPublisher`; never the raw SQS SDK.
- **Dedup:** platform-events' **inbox**. `inbox.ApplySchema` owns the `processed_events` table and is applied by `postgres.RunMigrations` before `0001_init`, which only grants on it. `inbox.NewStore(pool, consumeradapter.ConsumerName)` is the ledger, and `OffboardingConsumer.WithDedup(store)` wraps `Handle` in `inbox.Handler`: duplicates are skipped and counted in `platform_duplicate_messages_total{queue,event_type}`, and IDs are recorded only after success. `inbox.Store.Prune` runs the hourly 8-day retention sweep. `Handle` itself does no dedup.
- **Outbox:** not used. This service publishes zero events (a deliberate design, see `api/asyncapi.yaml`). If it ever publishes, use `events.Publisher` plus `pkg/outbox`.

golangci `depguard` rule `events-through-platform-events` bans the AWS SQS/SNS/EventBridge SDKs in all code, tests included.

## Database: through platform-pgcommon only

Every database connection, configuration and operation goes through platform-pgcommon (`platform-pgcommon/v2` v2.0.0):

- **Connections and config:** `pgcommon.ConfigFromEnv()` reads `DATABASE_URL`/`PG_*`, including `PG_STATEMENT_TIMEOUT`/`PG_LOCK_TIMEOUT`. `pgcommon.MigrationDSNFromEnv()` gives the migration DSN (`MIGRATION_DATABASE_URL`, which `loadConfig` requires whenever migrations run), and `pgcommon.NewPool` opens every pool, the migration preflight's one-connection pool included. `cmd/group-mapping/config.go` `finalizePgConfig` only adds the service's defaults (5s/3s), the lock-before-statement rule, forced PgBouncer mode, and `MinConns = 0` when `PG_MIN_CONNS` is unset.
- **Operations:** `pgcommon.RunInTx` / `RunInTxWithRetryOpts` with `pgcommon.Tx` / `Rows` / `TxOptions`. pgcommon applies the tenant GUC and the statement/lock timeouts transaction-locally on every transaction.
- **Errors:** `pgcommon.IsUniqueViolation` / `IsDeadlock` / `IsSerializationFailure` / `IsQueryCanceled` / `IsLockNotAvailable` / `IsConnectionException` / `IsInsufficientResources` / `IsOperatorIntervention` / `IsSystemError` / `IsPoolClosed` (`tenanttx.go` `wrapConnErr`).
- **Migrations and metrics:** `platform-pgcommon/v2/pkg/migrate.Runner`, and `pgmetrics.InitWithIdentity` on gincommon's registry.

golangci `depguard` rule `database-through-pgcommon` bans `github.com/jackc/*` (pgx, pgconn, pgxpool, pgerrcode, puddle) in all production code, test helpers included. Rule `database-through-pgcommon-tests` extends this to `_test.go` files: tests connect and query through pgcommon too (`NewPool`, `RunInTx`, `Pool.WithConn` with `pgcommon.Conn` for DDL outside a transaction, `pgcommon.ErrNoRows`). Only `pgconn`/`puddle` may be imported in tests, to build driver-error fixtures for `wrapConnErr`.

## Observability: through platform-gincommon only

Every log line, metric and span goes through platform-gincommon (v1.5.0 — the tracing, metrics-identity and logger APIs):

- **Logs:** gincommon's Zap logger (`pkg/logger.NewLogger(observability.NormalizeEnvironment(ENVIRONMENT))` — gincommon treats only `dev`/`local` as development, so `development` must be normalized), passed as `port.Logger`. Unwired paths and `main()`'s fatal exit use `observability.FallbackLogger` / `ReportFatal`, built the same way (not gincommon's `logger.Default()`, which reads `APP_ENV`/`ENVIRONMENT` raw). `LOG_LEVEL`/`LOG_SAMPLING` are read by gincommon. `DeadLetterHandler` logs through the context-aware logger (so `trace_id` is attached), and the consumer's reject, schema-violation and unknown-type lines carry `tenant_id`. The `group-mapping started` line reports `ginCfg.BuildVersion` (`BUILD_VERSION`, else the ldflags value), the same value as the metrics.
- **Metrics:** every service collector is built by gincommon's constructors (`gincommon.NewCounterVec` / `NewGaugeVec`) on `gincommon.MetricsRegisterer()`; gincommon refuses a name outside the derived `iam_group_mapping_` prefix and any `platform_*` name. Identity: every series carries `domain="iam"`, `service` (`APP_NAME`, else `group-mapping`) and `environment` (`dev|test|staging|prod`, normalized from `ENVIRONMENT` by `observability.NormalizeEnvironment` / `MetricsEnvironment`), injected centrally from `gincommon.Config{Domain, ServiceName, Environment}` (`gincommonConfig` in `telemetry.go`); the libraries get the same identity through `events.InitMetrics(events.MetricsIdentity{...}, reg, events.WithEventTypes(...))` and `pgmetrics.InitWithIdentity(pgmetrics.Identity{...}, reg)` on `gincommon.MetricsRegisterer()` itself (no wrapping registerer). `version` exists **only** on `platform_build_info`, by design; the `go_*`/`process_*`/`promhttp_*` runtime families carry none of these labels and are exempt. `/metrics` is `observability.MetricsHandler()` → `gincommon.MetricsHandler()`.
- **Traces:** the TracerProvider and propagator come from `gincommon.InitTracingWithConfig(tracingConfig(cfg, logger))`, which repeats the metrics identity (service, version, domain, normalized environment) and the service logger; gincommon reads the `OTEL_*` export settings itself. Tracers, span errors, trace IDs, outbound propagation and pgcommon's `db.query` hook are `gincommon.NewTracer` / `RecordSpanError` / `SpanTraceID` / `InjectTraceContext` / `NewSpanTracer`.

### Metric taxonomy: the Enterprise Platform Observability Standard

Details are in `docs/observability/` (README; `metric-registry.md`, GENERATED by `make metrics-inventory` via `.github/scripts/render-metric-registry.py` — never hand-edit; `migration.md`; `runbooks.md`, every alert's runbook). `docs/runbooks.md` holds only operational procedures not tied to an alert. Tiers: Tier 1 `platform_*` — this service emits none itself; Tier 2 `iam_*` — none adopted; Tier 3 `iam_group_mapping_*` — the ten in `metrics.go`; plus `tier: library` families on the same scrape: gincommon's `platform_http_*` and `platform_build_info`, platform-events' `platform_messages_*`, `platform_retry_total`, `platform_dlq_messages_total`, `platform_duplicate_messages_total`, `platform_dependency_request_seconds`, `platform_library_info`, … and pgcommon's `platform_db_*`. **`deploy/monitoring/metrics-inventory.yaml` is the contract.** A new or changed metric updates it in the same change, and CI fails otherwise:
- `make metrics-check` (`.github/scripts/check-metrics-standard.py`, then `render-metric-registry.py --check`; both also run by `validate-chart.sh`) checks the inventory against the registry mirror `deploy/monitoring/metrics-registry.yaml` (tiers, `_total`/`_seconds` suffixes, required labels, label vocabulary, prohibited labels, sunset), checks every rule, promtool test, dashboard, HPA and CI-script reference against the inventory, and fails when `metric-registry.md` is stale.
- `cmd/group-mapping/metrics_contract_test.go` scrapes the real `/metrics` wiring and checks it against the inventory (type, labels, required identity labels, `version` only on `platform_build_info`, prohibited labels).

Never add a `platform_*` or `iam_*` shared metric, label or label value without registry approval. Put a service-specific metric under `iam_group_mapping_`. Never set a required identity label (`domain`/`service`/`environment`) at a call site — they are injected centrally. There is no compatibility period: the pre-standard `group_mapping_*` names, the `group_mapping:*` recording-rule aliases and the HPA alias `group_mapping_requests_per_second` were removed outright (nothing had been deployed), and nothing legacy is served (`docs/observability/migration.md` maps the old names).

`internal/observability` only forwards to those APIs and holds the business metrics and the slog-style log wrapper. **No production code imports OpenTelemetry, Prometheus, `log/slog`, Zap or `log`**: golangci `depguard` rule `observability-through-gincommon` fails CI on any such import. Test files are exempt, for isolated registries and span recorders.

## Key Files to Know

- **`cmd/group-mapping/main.go`** — composition root. Runs two HTTP listeners: `HTTP_PORT` serves `router.Handler()` (GM-1..GM-6, `/healthz`, `/readyz`, docs) and `INTERNAL_HTTP_PORT` serves `router.InternalHandler()` (GM-I1 only) — split because the tenant-admin API trusts gateway identity headers, and on a shared port any internal caller could forge `x-tenant-roles`. Builds the one shared logger via `platform-gincommon/pkg/logger.NewLogger(observability.NormalizeEnvironment(cfg.Environment))` (Zap-backed; dev-console vs. production-JSON) and threads it into every layer — HTTP middleware, the SQS consumer, both services, `catalogclient` — with zero adapter code, since `internal/core/port.Logger` matches gincommon's and platform-events' own Logger shape exactly. Builds `pgcommon.Config` via `pgcommon.ConfigFromEnv()` (DATABASE_URL/PG_* — one DSN/pool-sizing implementation, matching `iam-user-profile`/`iam-org-membership`), applies `finalizePgConfig` (service defaults 5s/3s, `MinConns` 0 unless `PG_MIN_CONNS` is set, the lock-before-statement rule on pgcommon's parsed `Config.StatementTimeout`/`LockTimeout`, which pgcommon applies per transaction, and forced `PGBouncerMode = true`), then sets `GUCProvider`, `Logger` (`postgres.NewLoggerAdapter(logger)`, pgcommon's public `pkg/domain.Logger`) and `Tracer` (`observability.NewPgTracer`) (the library's own default for `PGBouncerMode` is `false`; `loadConfig` rejects an explicit `PG_BOUNCER_MODE=false`). With `MIGRATE_ONLY=true` it runs `postgres.RunMigrations(baseCtx, pgcommon.MigrationDSNFromEnv(), logger)` and exits before telemetry/pool setup (the Helm migration Job's mode). Otherwise, when `RUN_MIGRATIONS=true` (default; the chart sets `false`), it calls the same `RunMigrations` before opening the pool — embedded migrations applied in-process via `platform-pgcommon/v2/pkg/migrate.Runner` (platform-events' `inbox.ApplySchema` first). `MIGRATION_DATABASE_URL` is required for both modes — no fallback to `DATABASE_URL`, since the runner's session advisory lock does not survive PgBouncer. This ordering is required, not stylistic: the migration creates the `group_mapping_app` role (`NOLOGIN`, no password — the login password is provisioned out of band) on a fresh database, and `pgcommon.NewPool` eagerly `Ping()`s the pool it opens before returning. `/readyz`'s Postgres check is `newDBReadiness(pgPool, metrics)` (`readiness.go`). `initMetrics(ginCfg, logger)` (`telemetry.go`) builds the business metrics (`observability.NewMetrics`) and calls `events.InitMetrics(events.MetricsIdentity{Domain, Service, Environment}, gincommon.MetricsRegisterer(), events.WithEventTypes(consumeradapter.ConsumedEventTypes...))` and `pgmetrics.InitWithIdentity(pgmetrics.Identity{Domain, Service, Environment}, gincommon.MetricsRegisterer())` — the same identity as `ginCfg`, on gincommon's registerer itself (a labeling wrapper would double the labels and fail registration); registration warnings are logged, an invalid identity fails startup — so platform-events' consume-side collectors (`platform_messages_*`, `platform_dlq_messages_total`, `platform_duplicate_messages_total`, `platform_dependency_request_seconds{dependency="sqs",...}`, etc.) and pgcommon's `platform_db_*` collectors share one `/metrics` scrape with gincommon's HTTP metrics and the business metrics. `setupTelemetry` (`gincommon.InitTracingWithConfig(tracingConfig(cfg, logger))` with the metrics identity, then `ObservabilityMiddlewares`) must run first so that registerer exists, and `initMetrics` must run before `pgcommon.NewPool` (the pool registers its connection gauges only if pgmetrics is initialized). Wires Valkey, `catalogclient.NewClient`, the four Postgres repositories (three mapping repos, `GroupResolutionRepository`) plus platform-events' `inbox.NewStore(pgPool, consumeradapter.ConsumerName)`, both services, the router, `offboardingConsumer.Pipeline(...)` (a startup error — missing/malformed RedrivePolicy — fails with "build consumer pipeline"), and `events.NewSQSConsumer(..., handler, consumeradapter.Options(consumeradapter.Settings{...}, logger, metrics)...)` — `WithConcurrency`, `WithMaxReceiveCount(4)`, `WithDeadLetterHandler(DeadLetterHandler)`, `WithConsumerCodec(events.GlueDecodeCodec{})`, `WithDLQForwarding(dlqPublisher)` and the SQS timeouts (see `internal/adapter/inbound/consumer/options.go`) — with forwarding, the dead-letter handler logs, counts and returns nil so platform-events forwards the 5th delivery to the DLQ. Runs HTTP server, internal server, metrics server, SQS consumer, and `runProcessedEventsCleanup` (first sweep after up to 1 minute of startup jitter, then hourly) under an `errgroup`; shutdown order is HTTP + internal servers concurrently (`httpShutdownTimeout` 20s, longer than the 15s request timeout) → metrics server → SQS `Stop()` → deferred Valkey `Close` → deferred pool `DrainAndClose` (10s) → deferred `shutdownTelemetry` (the `InitTracingWithConfig` shutdown func, then `gincommon.Shutdown(logger)` flushing the Zap logger and tracer).
- **`cmd/group-mapping/config.go`** — collects every problem via `errors.Join`: `ENVIRONMENT` outside `dev|development|local|test|staging|production`; a boolean (`MIGRATE_ONLY`, `RUN_MIGRATIONS`, `VALKEY_TLS`, `DOCS_ENABLED`, `PG_BOUNCER_MODE`) that `strconv.ParseBool` rejects; `PG_BOUNCER_MODE=false`; `HTTP_PORT`/`INTERNAL_HTTP_PORT` (default 8081)/`METRICS_PORT` not all distinct; empty `CATALOG_SERVICE_BASE_URL`/`SQS_QUEUE_URL` (skipped under `MIGRATE_ONLY`), `CONSUMER_CONCURRENCY` outside 1..64 or non-integer, `SQS_VISIBILITY_TIMEOUT` (default 60s) outside 1s..12h, a non-positive `SQS_HANDLER_TIMEOUT`/`SQS_DRAIN_TIMEOUT` (defaults 30s/35s) or a drain timeout shorter than the handler timeout, an empty `MIGRATION_DATABASE_URL` when `MIGRATE_ONLY` or `RUN_MIGRATIONS` is true, malformed `PG_STATEMENT_TIMEOUT`/`PG_LOCK_TIMEOUT` (defaults 5s/3s) or a lock timeout that is `0` or ≥ the statement timeout; in production also `DOCS_ENABLED=true` without `DOCS_AUTH_TOKEN` and a `DATABASE_URL`/`PG_PASSWORD` containing the dev `group_mapping_app_dev_password`. `finalizePgConfig` (run on pgcommon's `ConfigFromEnv` warnings, which `main.go` logs first so a refused startup still reports every warning) also fails on a malformed `PG_MAX_CONNS`/`PG_MIN_CONNS` — pgcommon would silently fall back to its default (for `PG_MIN_CONNS`, 2). Covered by `config_test.go`. `main.go` also sets `http.Server.ReadTimeout: 10s`. Postgres settings (`DATABASE_URL`/`PG_*`/`PGBouncerMode`) are no longer part of this struct — they're read directly by `pgcommon.ConfigFromEnv()` in `main.go`.
- **`internal/adapter/outbound/postgres/{logger_adapter,migrate}.go`** — `LoggerAdapter` (port.Logger → pgcommon's `domain.Logger`) and `RunMigrations` (embeds `migrations/*.sql`, applies via `pgmigrate.Runner`, tracking table `pgcommon_migrations`; a Go preflight refuses an unsafe `group_mapping_app` on a one-connection pgcommon pool before the runner can mark anything dirty). DSNs come from pgcommon: `pgcommon.ConfigFromEnv()` (`DATABASE_URL`/`PG_*`) and `pgcommon.MigrationDSNFromEnv()` (`MIGRATION_DATABASE_URL`, required by `loadConfig` whenever migrations run — no timeout options).
- **`internal/core/domain/authorization.go`** — `Actor{UserID, Roles}` (built by the HTTP handlers from the gateway RequestContext and passed into every `Replace*`), `CanManageOwnerMappings` (only `tenant_owner`), `CheckOwnerMappingsUnchanged` (GM-5 guard: a non-owner's desired state must carry the tenant's `tenant_owner` mappings through unchanged — group names compared exactly, so not even a case-only rename — → else `ErrRoleAssignmentForbidden`, 403), `ReconcileSummary` (inserted/updated/deleted counts repositories return for the write audit log). `NormalizeGroupName` (trim + NFC) and `GroupKey` (NFC + Unicode case folding, `golang.org/x/text/cases`) live in `mappings.go`; `GroupKey` is the single case-folding authority — DTO duplicate checks, reconcile keys, the stored `group_key` column behind the unique indexes, and repository lookups (`group_key = ANY($2)`). Postgres `lower()` is not used anywhere.
- **`internal/core/domain/reconcile.go`** — `Reconcile[T any]` is the single generic diff algorithm behind every `PUT`. It only computes insert/delete by key equality — see `flows-and-concurrency.md` for the important caveat about same-key/changed-value rows (role_code changes) that it does *not* catch on its own.
- **`internal/core/service/group_mapping_service.go`** — `GroupMappingService`. `NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, resolver, cache, catalog, metrics, logger, tracer)`. `ReplaceDeptMappings` (GM-4) is the only write path that calls out to the Catalog Service (`validateDepartments`; a failure keeps its cause via `domain.WithCause`) before touching the repository. After a committed write, `invalidateMappingsCache` runs on `context.WithoutCancel` with a 1s timeout per attempt and one retry, incrementing `iam_group_mapping_cache_invalidation_failures_total` on final failure. `ResolveGroups` (GM-I1) normalizes names (trim/NFC, dedup by `GroupKey`, drop > 255 bytes; empty → no DB call), then makes one `port.GroupResolver.ResolveGroups` call — all three tables in one transaction on one connection (it used to be three concurrent transactions/connections per login) — and never touches the cache — a deliberate, documented invariant (GM-D3), not an oversight. A client cancellation (`context.Canceled`) is recorded as `result="canceled"` on `writes_total`/`resolution_calls_total`, not `error`.
- **`internal/core/service/offboarding_service.go`** — `HandleTenantOffboarded` deletes from all three mapping tables in three **independent**, individually-idempotent statements — not one shared transaction. Safe under partial-failure retry because each `DELETE ... WHERE tenant_id = $1` is a no-op on rows already gone.
- **`internal/adapter/inbound/http/router.go`** — `NewRouter(svc, postgres, cache, catalog Pinger, logger, tracer, metrics *observability.Metrics, buildVersion, docs DocsConfig)` returns a `*Router` owning two Gin engines (and pre-initializes `iam_group_mapping_request_timeouts_total` at 0 for every `/api/*` and `/internal/*` route): `Handler()` (public: GM-1..GM-6, `/healthz`, `/readyz`, docs — no `/internal/*`) and `InternalHandler()` (GM-I1 only). `requireOwnTenant()` (GM-D9 fix) rejects with 403 unless the gateway-verified tenant ID equals the `:id` path parameter — added specifically because RLS alone doesn't stop a `tenant_admin` of tenant A from naming tenant B's UUID in the URL. `DocsConfig.active()` gates the docs surface; docs are always on outside production, off by default in production (`DOCS_ENABLED=true` to enable), gated behind `DOCS_AUTH_TOKEN` (required in production when enabled; constant-time compare).
- **`internal/adapter/outbound/postgres/tenanttx.go`** — `withTenantTx(ctx, pool, tenantID, fn)` is the *only* sanctioned way any repository runs a tenant-scoped statement; it binds `app.tenant_id` transaction-locally via `pgcommon.WithGUCSet`, then writes through `pgcommon.RunInTxWithRetryOpts` (retries deadlock/serialization-failure SQLSTATEs with backoff+jitter); pgcommon starts every transaction (including `withPool`'s) with `set_config('statement_timeout'…, true), set_config('lock_timeout'…, true)`, so `PG_STATEMENT_TIMEOUT`/`PG_LOCK_TIMEOUT` hold with `DATABASE_URL` and behind PgBouncer. `lockTenantTable` takes `pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))`. Only `lockTenantTable`'s own `55P03` (the reconcile-lock wait timing out) becomes `409 mapping_conflict`. `wrapConnErr` first maps `query_canceled` (57014) or an expired deadline to `request_timeout` (503) — so a deadline that expires during a retry backoff is a 503, not a 409 — then `23505` and a deadlock/serialization failure (`40P01`/`40001`) that exhausted the retries to `mapping_conflict` (409), and remaps connectivity/resource/system SQLSTATEs (classes 08/53/57/58 via pgcommon's `IsConnectionException`/`IsInsufficientResources`/`IsOperatorIntervention`/`IsSystemError`; `57014` is matched first, as a timeout), any other `55P03` (`IsLockNotAvailable`, e.g. a read stuck behind a migration's DDL lock), and a closed pool (`IsPoolClosed`) to `domain.ErrDBUnavailable` (`503 db_unavailable`). Every classification is a `pgcommon.Is*` — no pgx/pgconn import. Everything else, including a plain business error, passes through unchanged.
- **`internal/adapter/outbound/postgres/{group_dept_role,group_tenant_role,group_dept}_repository.go`** — each `ReplaceMappings` takes the per-tenant, per-table advisory lock (`lockTenantTable` — the concurrency-control mechanism for concurrent PUTs; it serializes even a tenant's first PUT, which `FOR UPDATE` did not), reads current rows with a plain `SELECT`, calls `domain.Reconcile` (keyed by `domain.GroupKey`), bulk `DELETE ... WHERE id = ANY($1::uuid[])`, then one `UPDATE ... FROM unnest(...)` for retained-but-changed rows (spelling, and `role_code` on dept-role/tenant-role — the fix for a real silently-dropped-role-code bug, see CHANGELOG) and one `INSERT ... SELECT FROM unnest(...)` for all new rows — one statement each, not one per row, while the lock is held. `GroupResolutionRepository` (`group_resolution_repository.go`) implements `port.GroupResolver` for GM-I1; the per-repo `ResolveGroups` methods still exist.
- **platform-events `pkg/inbox`** — `inbox.Store` (`inbox.NewStore(pgPool, consumeradapter.ConsumerName)`) is the `inbox.Ledger` backing the offboarding consumer; `inbox.Handler` (via `OffboardingConsumer.WithDedup`) checks `IsProcessed` before `Handle` and `MarkProcessed`s only after it returns nil. Composite PK `(event_id, consumer)`, `consumeradapter.ConsumerName = "offboarding_consumer"`. The store runs its own `pgcommon.RunInTx` transactions on the pool, never `withTenantTx` — this table has no RLS policy. `inbox.Store.Prune(ctx, retention, batch)` passes `retention` through to `make_interval(secs => $2)` (scoped to this consumer), honoring sub-day precision exactly.
- **`internal/adapter/inbound/consumer/{pipeline,dlq,schema_validator}.go`** — `OffboardingConsumer.Pipeline(ctx, PipelineConfig{Ledger, Validator, DLQ, QueueURL})` is the handler `main.go` gives the consumer. From the outside in it runs:
  1. DLQ routing: `dlqReason` classifies `ErrSchemaViolation`/`ErrMalformedEnvelope`/`ErrPayloadMismatch`/`ErrStalePurge`, and `routeRejectsToDLQ` forwards them through `DLQPublisher.SendToDLQ` with `DLQReason` as the ORIGINAL SQS message (`events.SourceMessageFromContext`: raw body incl. Glue framing and `dataschema`, plus original attributes such as `traceparent`), then acks; only if the original is unavailable or rejected as `ErrDLQInvalidMessage` does it send the decoded envelope with `dataschema` cleared. At startup `checkDLQ` calls `ResolveDLQ`: `ErrDLQNotConfigured`/`ErrDLQInvalidRedrivePolicy` fail startup, any other error is logged and routing stays on (`SendToDLQ` re-resolves). If a forward fails the original error is returned (normal retry/redrive).
  2. `rejectMalformed` (empty type or non-UUID id, before the inbox).
  3. `validateConsumed` (skipped with a nil `Validator`): the embedded schema, where `ErrNoSchema` passes through.
  4. The inbox (`WithDedup`).
  5. `Handle`.

  `Pipeline` records no Tier 1 metrics: `platform_messages_*` etc. are platform-events' own, recorded around the handler (a forwarded reject counts as `platform_dlq_messages_total{reason="explicit"}`; this service's reason is on `iam_group_mapping_dead_lettered_messages_total{reason}`).

  The consumed schema must stay identical to the producer's (iam-org-membership `tenant_memberships_purged.json`), or real purges are rejected. `GroupMappingConsumedSchemaViolation` pages on `iam_group_mapping_dead_lettered_messages_total{reason="schema_violation"}`. Covered by `pipeline_test.go`, `schema_validator_internal_test.go` and `test/integration/consumer_dlq_floci_test.go`.
- **`internal/adapter/inbound/consumer/options.go`** — `Options(Settings{Concurrency, VisibilityTimeout, HandlerTimeout, DrainTimeout, QueueDepthInterval, DLQ}, logger, metrics)` (`QueueDepthInterval` → `events.WithQueueDepthMetrics`, `SQS_QUEUE_DEPTH_INTERVAL` 60s: `platform_queue_depth`/`platform_dlq_depth`, registry-proposed, graphed only — the backlog alerts stay on CloudWatch) is the exact option set `main.go` builds the consumer with: `WithConcurrency`, `WithMaxReceiveCount(4)` + `WithDeadLetterHandler(DeadLetterHandler(logger, metrics, forwarding))` (fires on the 5th delivery, just before SQS's redrive — at `5` it never fired), `WithConsumerCodec(events.GlueDecodeCodec{})` (Core publishes `TenantMembershipsPurged` Glue-encoded; without the decoder platform-events fails decode before `Handle`), `WithVisibilityTimeout`/`WithHandlerTimeout`/`WithDrainTimeout` (`SQS_*_TIMEOUT`), and, when `DLQ != nil`, `events.WithDLQForwarding(dlq)`: platform-events then forwards (raw body + attributes) a body that is not a valid envelope (`DLQReason` "malformed message body: ...") and the 5th delivery after `DeadLetterHandler` succeeds ("receive count N exceeded consumer max receive count 4"), deleting the source only once the forward succeeds. `DeadLetterHandler` logs, counts `iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}`, and returns nil when forwarding (an error otherwise, leaving SQS redrive as the backstop). Covered against real SQS by `test/integration/consumer_floci_test.go`.
- **`internal/adapter/inbound/consumer/offboarding_consumer.go`** — `Handle` (wrapped by `WithDedup` = `inbox.Handler(ledger, c.Handle)`, so the duplicate check — `platform_duplicate_messages_total{queue,event_type}` on a hit — runs before it, and `MarkProcessed` only after it returns nil, so a crash mid-cascade safely reprocesses on redelivery): errors on an **empty** type (never purges on a guess); acks an unwired event type — logs, increments `iam_group_mapping_unknown_event_acknowledged_total`, returns nil so the inbox records its id and a redelivered unknown type can't storm the consumer — validates `id`/`tenant_id` as UUIDs and that a payload `data.tenant_id`, if present, equals the envelope's, refuses (`ErrStalePurge` → forwarded to the DLQ) an envelope whose `time` is older than 8 days (`maxEventAge` = the `processed_events` retention, past which the dedup record may be gone; a zero timestamp is accepted; `STALE_PURGE_OVERRIDE_EVENT_IDS` via `AllowStaleEvents` lets confirmed ids through), then calls `OffboardingService.HandleTenantOffboarded`.
- **`internal/adapter/outbound/catalogclient/client.go`** — GM-4's only outbound HTTP dependency. Cache-aside on `gm:departments` (600s TTL), `singleflight`-collapsed fetches, 8 MiB response cap; each fetch carries `traceparent` and the caller's `x-request-id` (copied into the context by the router's `requestIDToContext`, read by `observability.InjectRequestID`); a cached list that rejects an ID is refetched once (else a department created <600s ago is a false 422; if the refetch fails the cached verdict stands). Fails closed both ways — cold cache + unreachable catalog → `503 catalog_service_unavailable`; reachable but unknown/inactive department → `422 department_not_in_catalog`. `Ping` (readiness) reuses the refresh path: a successful fetch within 10 minutes answers without I/O, otherwise it refreshes; any non-200 (incl. 401/403) is unhealthy.
- **`api/asyncapi.yaml`** / **`api/embed.go`** — the AsyncAPI 3.0 contract for the one event this service *consumes* (`TenantMembershipsPurged`), plus an explicit statement that it publishes zero events. `embed.go` is the single embed point (a prior hand-synced duplicate copy was retired — see CHANGELOG).
- **`internal/observability/metrics.go`** — the ten Tier 3 business collectors (the service builds no `platform_*` collector): `iam_group_mapping_writes_total{mapping_type,result}`, `iam_group_mapping_resolution_calls_total{result}`, `iam_group_mapping_tenant_offboarding_cascade_total{result}`, `iam_group_mapping_cache_hit_ratio{key}` (gauge, not pre-initialized), `iam_group_mapping_cache_requests_total{key,result}` (counter the cache-hit alert rates), `iam_group_mapping_cache_invalidation_failures_total`, `iam_group_mapping_unknown_event_acknowledged_total{consumer,event_type}`, `iam_group_mapping_db_up` (gauge set by `dbReadiness`; `GroupMappingDatabaseDown` alerts on it), `iam_group_mapping_dead_lettered_messages_total{queue,event_type,reason}` (`retries_exhausted`/`schema_violation`/`malformed_envelope`/`payload_mismatch`/`stale_purge`), `iam_group_mapping_request_timeouts_total{route}` (`RecordRequestTimeout`/`InitRequestTimeoutSeries` — requests the handlers answered `503 request_timeout`; gincommon's `platform_http_request_timeouts_total` counts only timeouts no handler answered, so `GroupMappingRequestTimeouts` fires on either). `event_type` labels are capped at 20 values + `other`. `GroupMappingDLQForwardFailing` (warning) alerts on `platform_messages_failed_total{reason="dead_letter_error"}` — a dead-letter handler or DLQ forward that failed; SQS redrive is the backstop.
- **`docs/swagger/`** — generated API spec (checked in); regenerate with `make swag`.
- **`test/testutil/postgres.go`** — testcontainers Postgres fixture; returns both an admin DSN (superuser) and an app DSN (`group_mapping_app`, the real `NOBYPASSRLS` runtime role, given its login password by `ALTER ROLE` after migrating) so RLS tests exercise the actual restricted role, not a superuser.
- **`cmd/group-mapping/readiness.go`** — `dbReadiness`, the Postgres `Pinger` `/readyz` gates on, over pgcommon's `Pool.Health`: a saturated pool whose server answered within 10s is busy, not down, so it reports ready without pinging (pinging through a full pool timed out on every pod at once under login load); otherwise it pings. Every result except that saturated-and-recently-alive shortcut (`Saturated && Healthy`) comes from a real ping and sets `iam_group_mapping_db_up`, so a saturated pool whose server stopped answering drives it to 0. Covered by `readiness_test.go`.
- **`internal/adapter/inbound/http/errors.go`** — `respondDomainError`: a client-canceled request answers `499 client_closed_request` with a debug log (checked before the domain code — a canceled query can surface wrapped as `db_unavailable`); no 500, no error span. A `request_timeout` answer increments `iam_group_mapping_request_timeouts_total{route=c.FullPath()}`.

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
