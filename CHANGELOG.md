# Changelog

All notable changes to group-mapping-jit-config are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`.github/workflows/changelog-check.yml` requires every PR touching
`cmd/`, `internal/`, `api/`, or `deploy/` to add an entry under
`## [Unreleased]`; `.github/scripts/verify-changelog-entry.sh` requires a
matching `## [X.Y.Z]` section before a version tag can be released.

## [Unreleased]

This service has never been deployed and no version has ever been tagged —
everything to date lives here under `[Unreleased]`.

### Added
- Initial implementation: system of record for `group_dept_role_mappings`,
  `group_tenant_role_mappings`, and `group_dept_mappings`, with GM-1..GM-6
  tenant-admin configuration APIs (full-replacement reconcile) and the
  internal JIT group-resolution API (GM-I1), cache-aside via Valkey.
- Catalog Service integration for GM-4 department validation.
- Tenant-offboarding consumer with idempotent, retry-safe cascade delete.
- PostgreSQL Row-Level Security on all three mapping tables, fail-closed
  under a missing tenant GUC and safe under PgBouncer-style pooling.
- OpenTelemetry tracing/metrics, structured logging, `/healthz`/`/readyz`.
- Helm chart, IAM policy reference, Prometheus alerting/SLO rules.
- `engine.HandleMethodNotAllowed`, `maxBodySize` (1 MiB cap), and
  `requireJSONContentType` middleware.
- Interactive API docs: landing page, Swagger UI, AsyncAPI catalog/spec.
- `preStop` lifecycle hook in the Helm `deployment.yaml`.

### Changed
- Bumped direct dependencies to latest: `jackc/pgx/v5` v5.10.0 → v5.11.0,
  `prometheus/client_model` v0.6.2 → v0.6.3, `go.opentelemetry.io/otel`(`/trace`)
  v1.45.0 → v1.46.0, `golang.org/x/sync` v0.22.0 → v0.23.0, and the
  `golangci-lint/v2` tool dependency v2.12.2 → v2.13.2. No behavior change;
  `go build`/`go vet`/`golangci-lint`/`govulncheck`/full test suite all clean.
- Retired the duplicate AsyncAPI spec copy — embedded once via `api/embed.go`.
- Expanded `api/asyncapi.yaml` with delivery/retry/replay semantics, a
  `consumed` tag, and an IAM-role security scheme.
- Routed observability through `platform-gincommon.ObservabilityMiddlewares`;
  switched tracing bootstrap to `platform-gincommon.InitTracing` and moved
  `OTEL_EXPORTER_OTLP_ENDPOINT` from HTTP/4318 to gRPC/4317.
- Migrated to `platform-pgcommon` v1.1.2 → v1.2.1 → v1.3.0: self-migration
  via `pkg/migrate.Runner` (embedded, in-process at startup, replacing the
  external `golang-migrate` CLI step), `pgcommon.ConfigFromEnv()` for
  connection config, `IsConnectionException`/`IsInsufficientResources`/
  `RunInTxWithRetryOpts` for SQLSTATE classification and write retries,
  `db_unavailable` (503) mapping for connectivity/resource failures.
- Migrated to `platform-gincommon` v1.2.1 → v1.3.0: logs, metrics, and
  traces now all pass through it end to end (`MetricsRegisterer`,
  `events.Init`/`pgmetrics.Init` sharing the same registerer, the shared
  Zap-backed logger replacing a hand-rolled `slog` logger).
- Migrated consume-side events, processed-message dedup, and SQS wiring to
  `platform-events` v1.4.0 conventions, matching sibling IAM services.
- Squashed the seven incremental migrations into a single `0001_init` —
  never deployed, so no partial history to preserve.
- Aligned GM-1..GM-6 DTOs, schema field names, `record_version`,
  `PG_BOUNCER_MODE`, `processed_events`' composite PK, and SQS consumer
  options with sibling-service precedent and the approved LLD.
- Synced `deploy/helm/group-mapping/templates/prometheusrule.yaml` with
  `deploy/monitoring/app-alerts.yml`.

### Fixed
- **Glue-encoded `TenantMembershipsPurged` could not be decoded** (LLD rev
  2.19). The consumer had no `events.WithConsumerCodec`, and iam-org-membership
  publishes this event through its Glue codec whenever its registry is
  configured; platform-events decodes `data` before `Handle` whenever
  `dataschema` is set, so every such message would have failed decode and
  ended in the DLQ with the tenant's mappings never purged. New registry-free
  `consumer.GlueDecoder`; `api/asyncapi.yaml`'s "plain JSON, no Glue header"
  claims corrected (trait renamed `platformEventsEnvelope`).
- **The dead-letter handler never fired.** `WithMaxReceiveCount(5)` made
  platform-events call it only on a 6th delivery, which SQS never makes (it
  redrives after the 5th). Now `WithMaxReceiveCount(4)`: `Handle` sees
  deliveries 1–4, `DeadLetterHandler` logs the 5th, then SQS moves the
  message. The consumer's options and dead-letter handler moved from
  `cmd/group-mapping/main.go` to `internal/adapter/inbound/consumer/options.go`
  (`Options`, `DeadLetterHandler`). Both fixes are proven against floci SQS
  by `test/integration/consumer_floci_test.go`, which fails without either.
- Bumped `google.golang.org/grpc` v1.83.1 → v1.83.2, fixing CVE-2026-84445
  (gRPC-Go xDS server DoS via a missing nil check) flagged by CI's Trivy
  scan; this service runs no gRPC server of its own, only an OTLP/gRPC
  trace-export client, but the fix applies regardless.
- Fixed a startup-ordering bug: migrations must run before
  `pgcommon.NewPool` opens the app pool, since the migration itself creates
  the `group_mapping_app` role the pool authenticates as.
- Fixed `ApplyStatementTimeout` appending a malformed `&options=...` suffix
  to a DSN with no existing query string.
- Fixed SQLSTATE classification to use the structured `*pgconn.PgError.Code`
  instead of substring-matching error text, excluding `query_canceled`.
- Fixed `ObservabilityMiddlewares`'s `ServiceName` resolution disagreeing
  between `router.go` and `telemetry.go` when `APP_NAME` was customized.
- Replaced `os.Setenv`-based environment mutation in `setupTelemetry` with
  a direct `gincommon.InitTracing` call.
- Fixed `ProcessedEventsRepository.CleanupExpired`/`Prune` flooring
  retention to whole-day granularity instead of the exact duration.
- Fixed a stale `TenantOffboarded` → `TenantMembershipsPurged` rename that
  hadn't fully propagated across code comments, docs, and configs.
- Fixed `catalogclient` sending wrong-case identity headers to the Catalog
  Service, breaking every department-validation call.
- Fixed the `/asyncapi` catalog page missing "Published"/"Consumed
  Messages" section headers.
- Fixed inaccuracies in the `TenantMembershipsPurged` payload schema.
- Fixed GM-2/GM-5 silently dropping a `role_code` change on an existing
  group name (reconcile only keyed on group name).
- Fixed a cross-tenant authorization gap in GM-1..GM-6 — a `tenant_admin`
  could act on another tenant's mappings via the path parameter — with a
  `requireOwnTenant` middleware.
- Added missing tracing/timeout instrumentation (`pgcommon.Config.Tracer`,
  `gincommon.TimeoutMiddleware`, W3C traceparent injection in
  `catalogclient`).
- Removed the dead `SQS_DLQ_URL` config value and `LOG_LEVEL` env var.
- Simplified `newMetrics`'s collector registration to a loop over a slice.

### Documentation
- Added `ARCHITECTURE.md`, `CONTRIBUTING.md`; rewrote `README.md`.
- Aligned the LLD, `ARCHITECTURE.md`, and `README.md` with the current code.

### Testing
- Statement coverage raised from ~56% to ~97.8%.
