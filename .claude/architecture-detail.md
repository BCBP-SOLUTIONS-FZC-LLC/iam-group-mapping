# Architecture Detail

Full directory tree, shared library dependencies, and dependency rules for `iam-group-mapping`.

## Directory Tree

```
iam-group-mapping/
├── api/
│   ├── asyncapi.yaml                  # AsyncAPI 3.0 spec — the ONE consumed event (TenantMembershipsPurged); explicitly documents that this service publishes zero events
│   └── embed.go                       # `//go:embed asyncapi.yaml` → AsyncAPISpec []byte — single embed point; GET /asyncapi(.yaml) serve this, not a disk read
├── cmd/group-mapping/
│   ├── main.go                        # composition root: shared logger, MIGRATE_ONLY short-circuit, pgcommon.ConfigFromEnv()+Pool (migrations in-process unless RUN_MIGRATIONS=false), Valkey, CatalogClient, services, router (HTTP_PORT + INTERNAL_HTTP_PORT listeners), SQS consumer, processed_events cleanup (startup sweep after ≤1m jitter, then hourly), graceful shutdown
│   ├── config.go                      # env-driven config + loadConfig() — joins every validation error; see key-files.md
│   ├── readiness.go                   # dbReadiness — /readyz's Postgres Pinger over pgcommon's Pool.Health: a saturated pool whose server answered within 10s is ready without a ping; otherwise pinged; every result but that Saturated&&Healthy shortcut sets iam_group_mapping_db_up
│   ├── telemetry.go                   # gincommon.InitTracingWithConfig (TracerProvider + OTLP + propagator, same identity as metrics), ObservabilityMiddlewares (metrics init), initMetrics (business + events.InitMetrics + pgmetrics.InitWithIdentity, before NewPool); returns an observability.Tracer
│   └── swagger_info.go                # swaggo @title/@description/@securityDefinitions annotations; entry point for `make swag`
├── internal/
│   ├── core/
│   │   ├── domain/                    # entities, enums, the reconcile algorithm, domain errors — zero internal imports
│   │   │   ├── mappings.go            # Base{ID,TenantID,RecordVersion,CreatedAt,UpdatedAt}; GroupDeptRoleMapping, GroupTenantRoleMapping, GroupDeptMapping (each with Validate()); DepartmentValidity; GroupResolution + NewGroupResolution() (guarantees non-nil empty slices); NormalizeGroupName (trim + NFC) and GroupKey (NFC + Unicode case folding via golang.org/x/text/cases — the single case-folding authority)
│   │   │   ├── authorization.go       # Actor, CanManageOwnerMappings, CheckOwnerMappingsUnchanged (GM-5 ownership rule; compares tenant_owner names exactly), ReconcileSummary
│   │   │   ├── dept_role.go           # DeptRole enum: preparator | reviewer | approver; AllDeptRoles() []DeptRole — authoritative list (GM-Q5 anchor; exhaustive test iterates this)
│   │   │   ├── tenant_role.go         # TenantRole enum: tenant_owner | tenant_admin | tender_admin | member; ValidateAssignableTenantRole rejects member; AllTenantRoles() []TenantRole
│   │   │   ├── reconcile.go           # Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T) — the generic full-replacement diff algorithm used by every PUT
│   │   │   └── errors.go              # Error{Code,Message}, NewError/CodeOf; codes incl. mapping_conflict (409), role_assignment_forbidden (403), db_unavailable (503); sentinels ErrInvalidRole, ErrInvalidRequest, ErrDepartmentNotInCatalog, ErrCatalogUnavailable
│   │   ├── port/                      # interfaces required by the core — depends only on domain
│   │   │   ├── repository.go          # GroupDeptRoleRepository, GroupTenantRoleRepository, GroupDeptRepository — each: GetMappings, ReplaceMappings, ResolveGroups, DeleteTenantMappings (no longer called by the cascade); GroupResolver (GM-I1: all three tables in one tenant tx); TenantMappingsPurger + PurgeCounts (the purge cascade, one tx)
│   │   │   ├── cache.go               # Cache — GetDepartments/SetDepartments, GetMappings/SetMappings/InvalidateMappings, InvalidateDepartments (drops gm:departments — called by CatalogConsumer on DepartmentCatalogChanged), Ping
│   │   │   ├── audit.go               # AL-5 entry-type + source-event-type consts, AuditEntryTypes; AuditRecord + WithAuditRecord/AuditRecordFromContext (the core's hand-off to the repository's tx); PurgeEvent{ID, OccurredAt}
│   │   │   ├── catalog.go             # CatalogClient — ValidateDepartments, Ping
│   │   │   ├── metrics.go             # MetricsRecorder — RecordCacheHit; CacheKeyDepartments/CacheKeyMappings consts
│   │   │   ├── service.go             # inbound ports: GroupMappingService (GM-1..GM-6 + ResolveGroups), TenantOffboardingService{HandleTenantOffboarded(ctx, tenantID, PurgeEvent)}
│   │   │   └── logger.go              # Logger interface only (matches platform-gincommon's/platform-events' Logger shape exactly — zero adapters)
│   │   └── service/                   # use cases — depends on domain, port, observability only
│   │       ├── group_mapping_service.go   # GroupMappingService: Replace*Mappings (validate → [catalog check for depts] → withWriteAudit (AuditRecord on ctx) → repo.ReplaceMappings → metrics → detached cache invalidate); ResolveGroups (GM-I1 via port.GroupResolver, always live, never cached)
│   │       └── offboarding_service.go     # OffboardingService.HandleTenantOffboarded — attaches the config.group_mapping.purged AuditRecord (key from the event id, OccurredAt from the envelope) → TenantMappingsPurger: all three deletes + the audit entry in ONE transaction
│   └── adapter/
│       ├── inbound/
│       │   ├── http/                  # Gin handlers, DTOs, middleware
│       │   │   ├── router.go              # NewRouter → *Router with two engines: Handler() (HTTP_PORT: GM-1..6, healthz/readyz, docs) and InternalHandler() (INTERNAL_HTTP_PORT: GM-I1 only); RBAC (requireRoles), requireOwnTenant (GM-D9 fix), docs surface gating, maxBodySize, requireJSONContentType, 405 handling, 15s timeout (gincommon Config.RequestTimeout), requestIDToContext (x-request-id → context for catalogclient)
│       │   │   ├── handlers.go            # shared handlers struct (svc, tracer, logger, metrics), parseTenantID helper
│       │   │   ├── handler_dept_roles.go      # GM-1/GM-2
│       │   │   ├── handler_dept_mappings.go   # GM-3/GM-4
│       │   │   ├── handler_tenant_roles.go    # GM-5/GM-6
│       │   │   ├── handler_resolution.go      # GM-I1 — mTLS-only, no RBAC in-process, internal engine only
│       │   │   ├── handler_health.go          # Pinger interface; /healthz (200, or 503 {status: unhealthy, audit_runner: stalled} while the optional liveness func — the audit Runner's Alive — errors), /readyz (503 only if Postgres fails; Valkey/Catalog "degraded", cached 30s; concurrent, 2s budget)
│       │   │   ├── handler_docs.go            # landing page (/, /docs), raw AsyncAPI spec (/asyncapi.yaml)
│       │   │   ├── asyncapi_catalog.go        # renders /asyncapi browsable catalog (Published/Consumed sections) from the parsed embedded spec, sync.Once
│       │   │   ├── swagger_theme.go           # BCBP dark-theme CSS for Swagger UI
│       │   │   ├── swagger_initializer.go     # custom swagger-initializer.js
│       │   │   ├── dto.go                     # wire DTOs — mappings required,max=500; groups required,max=1000; names trimmed; case-insensitive dup checks (domain.GroupKey)
│       │   │   └── errors.go                  # domainTypes (problem.MustType per domain code) + respondDomainError/respondInvalidRequest/bindJSON → gincommon.AbortWithProblem (client cancel → 499 CLIENT_CLOSED_REQUEST)
│       │   └── consumer/
│       │       ├── offboarding_consumer.go    # OffboardingConsumer — Handle: reject wrong type → validate UUIDs → refuse envelopes older than 8 days (maxEventAge) → HandleTenantOffboarded(PurgeEvent{env.ID, env.Timestamp}); permanent-reject sentinels ErrMalformedEnvelope/ErrPayloadMismatch/ErrStalePurge
│       │       ├── catalog_consumer.go        # CatalogConsumer(cache, metrics, logger, tracer) — Handle: OTel span, unknown type → ack, invalid UUID → error, DepartmentCatalogChanged → cache.InvalidateDepartments (2s timeout, best-effort); CatalogOptions(visibilityTimeout, logger, metrics): WithConcurrency(1), WithMaxReceiveCount(catalogDLQObserveReceiveCount=4), WithDeadLetterHandler(catalogDeadLetterHandler), GlueDecodeCodec, WithVisibilityTimeout, HandlerTimeout(10s), DrainTimeout(12s); catalogDeadLetterHandler: logs+counts dead_lettered_messages_total{reason="retries_exhausted"}, returns error for SQS redrive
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
│           │   ├── tenant_purge_repository.go   # TenantPurgeRepository (port.TenantMappingsPurger) — lockTenantTable + DELETE per table, then Auditor.record, in ONE withTenantTx
│           │   ├── audit.go               # Auditor — enqueues the ctx's AuditRecord into pending_audit_entries on the write's tx via auditoutbox.Enqueuer; key from KeyParts or (entry_type, tenant, reconcile id minted in-tx); group_names truncation to AUDIT_MAX_METADATA_BYTES; invalid entries skipped, never fail the write
│           │   ├── group_resolution_repository.go   # GroupResolutionRepository (port.GroupResolver) — GM-I1's three lookups in ONE withTenantTx on one connection
│           │   ├── startup_check.go       # VerifyRuntime — main refuses to start on a SUPERUSER/BYPASSRLS role or membership, membership of group_mapping_audit_drainer, a role owning a mapping table or pending_audit_entries, RLS not enabled+forced / tenant_isolation policy missing (on pending_audit_entries: tenant_isolation the only permissive policy), or a table (resolved via to_regclass) missing or lacking group_key (ErrUnsafeRuntimeRole); VerifyDrainerRuntime — buildAudit refuses an unsafe AUDIT_DRAINER_DATABASE_URL role (ErrUnsafeDrainerRole: SUPERUSER/BYPASSRLS, member of group_mapping_app or such a role, owns pending_audit_entries, or any privilege on a mapping table or processed_events)
│           │   ├── logger_adapter.go      # LoggerAdapter — port.Logger → pgcommon's pkg/domain.Logger (Config.Logger, migrate.Runner.Logger)
│           │   ├── migrate.go             # //go:embed migrations/*.sql + RunMigrations — inbox.ApplySchema, auditoutbox.ApplySchema, then the service's migrations via pgmigrate.Runner (Helm Job with MIGRATE_ONLY, or at startup)
│           │   └── migrations/            # embedded SQL: 0001_init (group_key columns + uq_*_group_key* indexes, group_mapping_app NOLOGIN/no password) and 0002_audit_outbox (RLS + grants on pending_audit_entries, group_mapping_audit_drainer role + audit_drainer_all policy) — see database.md
│           ├── valkey/
│           │   ├── client.go              # NewClient(ClientConfig) — go-redis/v9
│           │   └── cache.go               # Cache impl — gm:departments (600s TTL), gm:mappings:{tenant}:local (120s TTL, SET NX; invalidation = 15s __invalidated__ fence)
│           └── catalogclient/
│               └── client.go              # CatalogClient impl — HTTP to Catalog Service, cache-aside on gm:departments, singleflight, 8 MiB cap, refetch-once on cached rejection; forwards traceparent + x-request-id; Ping reuses the refresh path (fetch within 10 min → no I/O; any non-200 unhealthy)
│   └── observability/
│       ├── metrics.go                 # Metrics struct — twelve Tier 3 iam_group_mapping_* collectors, built by gincommon.NewCounterVec/NewGaugeVec on gincommon.MetricsRegisterer(); Domain/ServiceName consts, NormalizeEnvironment/MetricsEnvironment (dev|test|staging|prod), InitForTest, MetricsHandler; LogField* constants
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

## Shared Library Dependencies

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
- `platform-audit` (v0.1.0, outbox mode) — `auditoutbox.ApplySchema` (`pending_audit_entries`, from `RunMigrations`), `CheckEnqueueAccess`, `Enqueuer` (wrapped by `postgres.Auditor`), `Runner` (delivery to Audit Log AL-5, on the `audit_drainer` pool), `pkg/config` (`FromLookup`: the `AUDIT_*` variables), `audit.InitMetrics` (`platform_audit_*`), `audittest` in tests, and the `audittypecheck` tool (`make audit-typecheck`). An audit outbox only — no event is published.

No `replace` directives. golangci `depguard` rule `platform-libraries-current-major` bans the pre-`/v2` import paths of platform-events and platform-pgcommon.

No other `BCBP-SOLUTIONS-FZC-LLC` modules are imported. Notably **not a dependency:** anything Glue/Schema-Registry related — no registry client, no `GLUE_REGISTRY_*` config, because this service publishes nothing to SNS. Inbound Glue headers are stripped by the in-repo, registry-free `events.GlueDecodeCodec` (platform-events).

## Dependency Rules

Enforced in CI via `go-arch-lint` (`.go-arch-lint.yml`, `deepScan: false`):

- `domain` — `anyVendorDeps: true`; no internal imports at all.
- `port` — `mayDependOn: [domain]`.
- `service` — `mayDependOn: [domain, port, observability]`.
- `observability` — `anyVendorDeps: true`.
- `adapters_inbound` (`http`, `consumer`) — `mayDependOn: [service, port, domain, observability, docs_swagger, api]`.
- `adapters_outbound` (`postgres`, `valkey`, `catalogclient`) — `mayDependOn: [port, domain, observability]`.
- `cmd` — `mayDependOn: [domain, port, service, observability, adapters_inbound, adapters_outbound, docs_swagger, api]`.

Nothing in `core/` may import `adapter/`. `api/` (the embedded AsyncAPI package) is declared as its own component (`anyVendorDeps: true`, no internal deps) so arch-lint doesn't flag the import in `asyncapi_catalog.go`/`handler_docs.go` that serves/renders the embedded spec.
