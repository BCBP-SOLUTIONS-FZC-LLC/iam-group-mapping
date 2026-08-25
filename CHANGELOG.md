# Changelog

All notable changes to group-mapping-jit-config are documented here.

The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).
`.github/workflows/changelog-check.yml` requires every PR touching
`cmd/`, `internal/`, `api/`, or `deploy/` to add an entry under
`## [Unreleased]`; `.github/scripts/verify-changelog-entry.sh` requires a
matching `## [X.Y.Z]` section before a version tag can be released.

## [Unreleased]

### Changed
- Squashed the seven incremental migrations (`0001_enums` .. `0007_app_role`)
  into a single `0001_init` — this service has never been deployed, so there
  is no environment with partial history to preserve. Resulting schema is
  identical.

### Fixed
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
