# Changelog

All notable changes to group-mapping-jit-config are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`.github/workflows/changelog-check.yml` requires every PR touching
`cmd/`, `internal/`, `api/`, or `deploy/` to add an entry under
`## [Unreleased]`; `.github/scripts/verify-changelog-entry.sh` requires a
matching `## [X.Y.Z]` section before a version tag can be released.

## [Unreleased]

### Changed
- `events.Init(serviceName, buildVersion)` is now called at startup
  (alongside `pgmetrics.Init`), registering `platform-events`' own
  consume-side Prometheus collectors (`events_consumed_total`,
  `events_consume_duration_seconds`, `sqs_receive_errors_total`,
  `sqs_delete_errors_total`, `sqs_visibility_extension_errors_total`,
  `events_codec_decode_total`/`_duration_seconds`,
  `platform_events_build_info`) — previously dark on `/metrics` despite the
  SQS consumer being fully wired, matching `iam-org-membership`'s own
  `events.Init` call. Audited the rest of this service's events/outbox/dedup
  usage against `iam-user-profile`/`iam-org-membership` and confirmed it
  already conforms: the `IdempotencyStore` port matches `iam-user-profile`'s
  canonical shape one-for-one, the outbox pattern genuinely doesn't apply
  (this service publishes zero events), and the extra
  `WithDeadLetterHandler`/`WithMaxReceiveCount(5)` observability (neither
  sibling sets these) was kept as a deliberate superset, not stripped.
- Fixed a stale `TenantOffboarded` → `TenantMembershipsPurged` rename that
  never fully propagated past the code/AsyncAPI-spec/LLD when it was first
  made: `README.md`, `ARCHITECTURE.md` (including two sequence-diagram
  message/call-signature corrections and its `.mmd` mirrors),
  `CONTRIBUTING.md`, `cmd/group-mapping/{main.go,swagger_info.go}` doc
  comments (regenerated `docs/swagger/`), `internal/core/port/idempotency.go`,
  `internal/adapter/inbound/http/{asyncapi_catalog.go,handler_docs.go}`
  (including the live docs-landing-page HTML), `deploy/iam/README.md`,
  `deploy/monitoring/{app-alerts.yml,slo-rules.yml}`,
  `deploy/helm/group-mapping/{values.yaml,templates/prometheusrule.yaml}`,
  and every `.github/` issue/PR template and `SECURITY.md`.
- Database connection, configuration, and migration execution now pass
  through `platform-pgcommon` the same way `iam-user-profile` and
  `iam-org-membership` do. Upgraded `platform-pgcommon` v1.1.2 → v1.2.1
  (retypes `Config.Logger`/`migrate.Runner.Logger` against a public
  `pkg/domain.Logger`, previously an internal, externally-unimplementable
  interface). `main.go` now builds `pgcommon.Config` via
  `pgcommon.ConfigFromEnv()` instead of hand-parsing `DATABASE_URL`
  (`config.go`'s `DatabaseURL`/`PGBouncerMode` fields are removed); a new
  `LoggerAdapter` (`internal/adapter/outbound/postgres/logger_adapter.go`)
  activates pgcommon's slow-query `SlowQueryTracer` through this service's
  own Zap-backed sink; and this service now self-migrates — its migration
  (moved from repo-root `migrations/` to
  `internal/adapter/outbound/postgres/migrations/`) is embedded into the
  binary and applied in-process at startup via
  `platform-pgcommon/pkg/migrate.Runner`, replacing the external
  `golang-migrate` CLI step (the `docker-compose.yml` `migrate` service and
  the `Makefile`'s `migrate-up`/`migrate-down`/`migrate-create` targets are
  removed). New env var `MIGRATION_DATABASE_URL`, mirroring both siblings.
  `test/testutil/postgres.go` now calls the same migration-application
  function production uses. Also corrects a long-standing inaccurate LLD
  claim that `IsUniqueViolation`/`IsCheckViolation`/`IsForeignKeyViolation`
  map to HTTP codes in the error taxonomy — no code path ever called them.
- Logging now goes through the same Zap-backed logger `iam-user-profile`
  and `iam-org-membership` build via `platform-gincommon/pkg/logger.NewLogger`,
  replacing a hand-rolled `slog.NewJSONHandler` logger plus two bespoke
  slog-to-vendor-interface adapters. `internal/core/port.Logger` now matches
  `platform-gincommon`'s and `platform-events`' own Logger shape exactly, so
  the single logger built in `main.go` satisfies both directly; a new
  `port.SlogStyleLogger` preserves every existing slog-style call site and
  adds OTel `trace_id` correlation those calls previously lacked. Removed
  the now-dead `LOG_LEVEL` env var (`config.go`, `.env.example`,
  `docker-compose.yml`, `values.yaml`) — the logger's format is now
  controlled solely by `ENVIRONMENT` (dev-console vs. production-JSON),
  matching gincommon's own convention.
- Squashed the seven incremental migrations (`0001_enums` .. `0007_app_role`)
  into a single `0001_init` — this service has never been deployed, so there
  is no environment with partial history to preserve. Resulting schema is
  identical.

### Fixed
- Fixed a startup-ordering bug introduced by the self-migration change above:
  `main.go` opened the app-role `pgcommon.Pool` (`DATABASE_URL`,
  `group_mapping_app`) before running `postgres.RunMigrations`, but the
  migration itself is what creates the `group_mapping_app` role via
  `CREATE ROLE ... IF NOT EXISTS`. `pgcommon.NewPool` eagerly `Ping()`s the
  pool it opens, so on a genuinely fresh database (no prior deploy, no
  pre-existing role) startup failed every time with `password
  authentication failed for user "group_mapping_app"` — this service has
  never been deployed, so every real first deploy would have hit this. Only
  surfaced now because earlier verification of self-migration used the same
  superuser role for both `DATABASE_URL` and `MIGRATION_DATABASE_URL`,
  masking the ordering dependency. Fixed by running
  `postgres.RunMigrations` before `pgcommon.NewPool` in `main.go`. Verified
  against a wiped Postgres volume: `migrations: applied up to version 1`
  now logs before the app pool opens, followed by a clean
  `group-mapping started`.
- `catalogclient` now sends lowercase `x-user-id`/`x-tenant-id`/`x-tenant-roles`
  headers to Catalog Service (previously `X-User-Id`/`X-User-Roles` only),
  fixing every department-validation call.
- Offboarding consumer dispatches on `TenantMembershipsPurged` (renamed from
  `TenantOffboarded` upstream); `api/asyncapi.yaml` and the LLD updated to
  match, including the example payload's `source` field.
- `/asyncapi` catalog page now groups messages under "Published Messages"/
  "Consumed Messages" instead of one untitled section.
- `TenantOffboardedPayload` schema corrected: removed a false claim about the
  `time` field, added missing `ip_address`/`user_agent` properties.
- GM-2/GM-5: a `role_code` change on an existing group name was silently
  dropped by `ReplaceMappings` (reconcile keys only on group name). Fixed with
  an explicit `UPDATE` for retained-but-changed rows.
- Cross-tenant authorization gap in GM-1..GM-6: a `tenant_admin` could act on
  another tenant's mappings by naming that tenant's UUID in the path. Fixed
  with a `requireOwnTenant` middleware.
- Brought GM-1..GM-6 DTOs, schema field names, and the Catalog Service
  integration into conformance with the approved LLD (field renames, shared
  `{"mappings": [...]}` envelope, GM-D3 cache semantics).
- Aligned `record_version` (now `bigint` with a check constraint),
  `PG_BOUNCER_MODE`, `processed_events`' composite `(event_id, consumer)` PK,
  and SQS consumer options (`WithMaxReceiveCount(5)`, dead-letter handler)
  with sibling-service precedent.
- Added `pgcommon.Config.Tracer`, `gincommon.TimeoutMiddleware(15s)`, and W3C
  traceparent injection in `catalogclient`, closing three tracing/timeout gaps.
- Removed the dead `SQS_DLQ_URL` config value and its leftover
  `docker-compose.yml` reference.
- Synced `deploy/helm/group-mapping/templates/prometheusrule.yaml` with
  `deploy/monitoring/app-alerts.yml` (missing alerts, runbook annotations,
  severity/label drift).

### Changed
- Retired the duplicate AsyncAPI spec copy — now embedded once via
  `api/embed.go`.
- `api/asyncapi.yaml` expanded with delivery/retry/replay semantics, a
  `consumed` tag, and an IAM-role security scheme.
- Observability routed through `platform-gincommon`'s
  `ObservabilityMiddlewares` (panic recovery, request-id, tracing, metrics,
  structured logging); alerts updated to the new metric names.
- Tracing bootstrap now uses `platform-gincommon.InitTracing`;
  `OTEL_EXPORTER_OTLP_ENDPOINT` moved from HTTP/4318 to gRPC/4317.

### Added
- `engine.HandleMethodNotAllowed = true` — 405 instead of 404 on a
  wrong-verb request.
- `maxBodySize()` middleware — 1 MiB cap on POST/PUT/PATCH bodies.
- `requireJSONContentType` middleware on GM-2/GM-4/GM-5/GM-I1.
- Interactive API docs: landing page, Swagger UI (`/swagger`), raw AsyncAPI
  spec (`/asyncapi.yaml`), browsable AsyncAPI catalog (`/asyncapi`), BCBP dark
  theme.
- `preStop` lifecycle hook in `deployment.yaml`.

### Documentation
- Added `ARCHITECTURE.md`, `CONTRIBUTING.md`; rewrote `README.md`.
- Aligned the LLD, `ARCHITECTURE.md`, and `README.md` with the current code
  across several sections (embed point, event naming, cache semantics).

### Testing
- Statement coverage raised from ~56% to ~97.8%.

## [1.0.0] - 2026-08-14

### Added
- Initial implementation: system of record for `group_dept_role_mappings`,
  `group_tenant_role_mappings`, and `group_dept_mappings`.
- Tenant-admin configuration APIs (GM-1..GM-6) with full-replacement
  reconcile semantics on every PUT.
- Internal JIT group-resolution API (GM-I1), cache-aside backed by Valkey.
- Catalog Service integration for GM-4 department validation.
- `TenantOffboarded` consumer with idempotent, retry-safe cascade delete.
- PostgreSQL Row-Level Security on all three mapping tables, fail-closed
  under a missing tenant GUC and safe under PgBouncer-style connection
  pooling.
- OpenTelemetry tracing/metrics, structured slog logging, `/healthz` and
  `/readyz`.
- Helm chart, IAM policy reference, and Prometheus alerting/SLO rules
  under `deploy/`.
