# Security

## Tenant isolation

- RLS policy on every tenant-scoped table (`group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings`) keyed on `app.tenant_id` GUC, bound transaction-locally by `platform-pgcommon` via `withTenantTx`.
- Runtime DB role `group_mapping_app` is `NOBYPASSRLS` — never granted `BYPASSRLS`, by any migration, ever.
- Full detail: `database.md`.

## Trust boundary

- **JWT validation happens upstream**, not in this service — the request-flow diagram states "JWT already validated upstream" at the gateway.
- **Trusted headers** on the public GM-1..GM-6 group: `X-Tenant-Id`, `X-User-Id`, `X-Roles`, parsed by `gincommon.ProtectedMiddlewares` into a `RequestContext`. The internal GM-I1 route explicitly skips `ProtectedMiddlewares` entirely.
- **RBAC:** `requireRoles("tenant_admin", "owner")` on every GM-1..GM-6 route — anything else is `403 forbidden`.
- **`requireOwnTenant()` (GM-D9 security fix):** rejects `403 forbidden` unless the gateway-verified `rc.TenantID` equals the `:id` path parameter — added specifically to close the gap where a `tenant_admin` of tenant A could read/overwrite tenant B's mappings by naming tenant B's UUID in the URL. This runs *before* the tenant id is ever bound to the RLS GUC.
- **GM-I1 (internal JIT resolution):** no RBAC, no header parsing in-process at all. Enforcement is entirely the mTLS network boundary/mesh policy — application code performs no authorization check here; tenant isolation is enforced by RLS alone once the tenant id from the path is bound to the GUC.
- **Docs-surface auth:** `DocsConfig{Environment, Enabled, AuthToken}`. Docs are active if `Environment != "production"` OR `DOCS_ENABLED=true`. If active **and** `Environment == "production"` **and** `DOCS_AUTH_TOKEN` is set, every docs route requires `Authorization: Bearer <DOCS_AUTH_TOKEN>` (401 otherwise). Every docs response also gets `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, and a CSP header.
- **Request hardening:** `maxBodySize()` caps POST/PUT/PATCH bodies at 1 MiB; `requireJSONContentType()` rejects non-JSON bodies with 415; `engine.HandleMethodNotAllowed = true` returns 405 (not 404) for a wrong verb; `gincommon.TimeoutMiddleware(15s)` bounds the whole request.

# Observability

## Metrics (`internal/observability/metrics.go`)

| Metric | Type | Labels | Measures |
|---|---|---|---|
| `group_mapping_writes_total` | Counter | `mapping_type` (`dept_role`\|`tenant_role`\|`dept`), `result` (`success`\|`error`) | GM-2/GM-4/GM-6 reconcile writes |
| `group_mapping_resolution_calls_total` | Counter | `result` | GM-I1 JIT resolution calls |
| `group_mapping_tenant_offboarding_cascade_total` | Counter | `result` | Tenant-offboarding cascade-delete operations |
| `group_mapping_cache_hit_ratio` | Gauge | `key` (`gm:departments`\|`gm:mappings`) | Cache hit ratio since process start per cache region, from atomic hit/miss counters fed by `RecordCacheHit(key, hit bool)` |
| `group_mapping_unknown_event_acknowledged_total` | Counter | `consumer`, `event_type` | An SQS delivery whose type has no wired handler — acked + `MarkProcessed`d anyway (`dedup.go`'s `ackUnknown`), so redelivery can't storm; sustained nonzero means a producer added a new type |
| `group_mapping_processed_events_duplicates_total` | Counter | `consumer` | An SQS redelivery filtered by the `processed_events` composite-PK check (`dedup.go`'s `skipDuplicate`) |

All six are plain `prometheus.CounterVec`/`GaugeVec` collectors registered directly onto `gincommon.MetricsRegisterer()` (`observability.NewMetrics`, called once at startup) — **not** OTel `Meter` instruments funneled through a separate `MeterProvider`; gincommon has no OTel `Meter` API of its own, so this service's business metrics are Prometheus-native from the start. Plus gincommon-provided RED metrics from `ObservabilityMiddlewares`, scraped on the same `/metrics` endpoint: `http_requests_total{method,route,status_class,error_class}`, `http_request_duration_seconds{...}`, `http_request_timeout_total{method,route}` (from the 15s `TimeoutMiddleware`). Plus `pgcommon`/`platform-events` query and consume-side metrics, activated via `pgmetrics.InitWithRegisterer(serviceName, buildVersion, gincommon.MetricsRegisterer())` and `events.InitWithRegisterer(...)` (same registerer) plus `Config.Tracer` in `main.go` — one `/metrics` scrape serves HTTP + business + events + pg collectors together.

## Tracing & logging

- OTel tracing bootstrapped by `gincommon.InitTracing(serviceName, buildVersion, endpoint)` (`cmd/group-mapping/telemetry.go`'s `setupTelemetry`, values already resolved in Go — not `InitTracingFromEnv`'s env-reading convention) over OTLP/gRPC; endpoint must be a bare `host:port`, no scheme — also installs the global W3C propagator.
- Business metrics are Prometheus collectors on gincommon's shared registerer (see Metrics above) — there is no separate OTel `MeterProvider` for app-level instruments; a prior revision that mutated the process's own environment (`os.Setenv`) to feed `InitTracingFromEnv` was replaced with the direct `InitTracing` call above.
- Span sources: gincommon's HTTP server span per request, child spans per service method (`GroupMappingService`/`OffboardingService`/`OffboardingConsumer`), and pgcommon's own `db.query` spans via `Config.Tracer` (`postgres.NewOTelTracer`).
- Logging: one Zap-backed `port.Logger` built via `platform-gincommon/pkg/logger.NewLogger(cfg.Environment)` in `main.go` — dev-console format for `ENVIRONMENT=dev`/`development`/`local`, JSON otherwise — matching `iam-user-profile`'s and `iam-org-membership`'s own wiring. It's passed into every layer (HTTP middleware via `gincommon.Config.Logger`, the SQS consumer via `events.SQSConfig.Logger`, the core services, `catalogclient`) with zero adapter code at any boundary, since `internal/core/port.Logger` (Debug/Info/Warn/Error(msg, map[string]any)) matches gincommon's and platform-events' own Logger shape exactly. `port.SlogStyleLogger` wraps it for call sites written in slog's alternating-key/value style (services, the consumer, catalogclient), attaching the OTel `trace_id` on every `*Context` call. Structured field constants: `LogFieldTraceID="trace_id"`, `LogFieldRequestID="request_id"`, `LogFieldTenantID="tenant_id"`, `LogFieldUserID="user_id"`. Gincommon's `http_request` log line carries `trace_id, request_id, tenant_id, user_id, method, route, status, duration_ms`. No dedicated PII-redaction/scrubbing logic exists — logging here is field-based (IDs, not free-text bodies), which is the implicit mitigation. `gincommon.Shutdown(logger)` (in `telemetry.Shutdown`) flushes the Zap logger's buffered writes and the TracerProvider together on exit.

## Health

- **`/healthz`** — pure liveness, always `200 {"status":"ok"}`, never inspects any dependency.
- **`/readyz`** — checks Postgres, Valkey, and the Catalog Service via a shared `Pinger` interface, each with a 3s timeout. **Any** failure → `healthy=false` → `503` with per-dependency status. (Note: `ARCHITECTURE.md` states Valkey alone shouldn't fail readiness, but the actual `handler_health.go` code treats all three dependencies identically — the code is authoritative; treat the doc note as stale until reconciled.)
- `terminationGracePeriodSeconds: 80` in the Helm chart, covering a documented shutdown budget: 5s preStop sleep + 10s HTTP/metrics server shutdown + up to 30s SQS drain + 10s Postgres pool drain + 5s OTel shutdown.

# Configuration

**Key env vars** (`cmd/group-mapping/config.go` unless noted):

| Variable | Default | Notes |
|---|---|---|
| `HTTP_PORT` | `8080` | Public API server port |
| `METRICS_PORT` | `9090` | `/metrics` server, separate port |
| `DATABASE_URL` | — (**required**) | Postgres DSN for the `group_mapping_app` runtime role. Read by `pgcommon.ConfigFromEnv()` in `main.go`, not `config.go` — no explicit "required" check remains; an empty/invalid DSN fails clearly at `pgcommon.NewPool` instead |
| `PG_HOST`/`PG_PORT`/`PG_USER`/`PG_PASSWORD`/`PG_DBNAME`/`PG_SSLMODE` | `localhost`/`5432`/—/—/—/`require` | DSN parts used only when `DATABASE_URL` is unset (`ConfigFromEnv()`) |
| `PG_MAX_CONNS`/`PG_MIN_CONNS`/`PG_SLOW_QUERY_THRESHOLD` | `10`/`2`/`200ms` | Pool sizing + the threshold above which pgcommon logs a query at WARN through `LoggerAdapter` |
| `MIGRATION_DATABASE_URL` | — (falls back to `DATABASE_URL`/`PG_*`) | DSN this service uses to apply its own migrations at startup (`postgres.RunMigrations`) — must bypass PgBouncer and point at a role with DDL privileges, never `group_mapping_app` |
| `PG_BOUNCER_MODE` | `true` | Forces transaction-local RLS GUC binding — required for correct RLS under a pooled connection; deliberately not pgcommon's own `false` default. Applied in `main.go` (not `config.go`) as an override on top of `ConfigFromEnv()` |
| `VALKEY_ADDR` | `localhost:6379` | Valkey/Redis address |
| `VALKEY_PASSWORD` | `""` | Valkey auth password |
| `CATALOG_SERVICE_BASE_URL` | — (**required**) | Base URL of the Catalog Service (GM-4 department validation) |
| `SQS_QUEUE_URL` | — (**required**) | `tenant-lifecycle-groupmap-q` queue URL |
| `AWS_REGION` | `us-east-1` | Region for the SQS client |
| `CONSUMER_CONCURRENCY` | `4` | Read directly in `main.go` (not `config.go`); `events.WithConcurrency` for the SQS consumer |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `""` | OTLP/gRPC collector endpoint, bare `host:port` |
| `ENVIRONMENT` | `production` | Gates the docs-surface default, the OTel resource attribute, and the logger's dev-console vs. production-JSON format |
| `DOCS_ENABLED` | `false` | Exposes the docs surface when `ENVIRONMENT=production` (always on otherwise) |
| `DOCS_AUTH_TOKEN` | `""` | If set (and in production), requires `Authorization: Bearer <token>` on all docs routes |

Not read by Go code, but present in `.env.example` for infra tooling: `AWS_ENDPOINT_URL` (Floci override), `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` (static Floci creds). `ProcessedEventsCleanupInterval` is hard-coded to `time.Hour` in `main.go`, not env-driven. **No `SQS_DLQ_URL` exists** — the DLQ is configured entirely via the source queue's SQS redrive policy, not by this service.

See `.env.example` for the full list.

# CI/CD

GitHub Actions (`.github/workflows/`):

1. **`ci.yml`** — on push/PR to `main`/`master` (paths-ignore `**.md`, `docs/architecture/**`):
   - `validate-test` (reusable `validate-test.yml`) + `validate-quality` (reusable `validate-quality.yml`) in parallel
   - `build-image` — Hadolint → `.dockerignore` check → Buildx build (amd64-only, cache-to/from GHA+registry, `go_private_token` secret), no push
   - `trivy` (needs `validate-test`, `build-image`) — CRITICAL/HIGH/UNKNOWN scan, `exit-code: 1`; SARIF upload; CycloneDX SBOM artifact
   - `smoke` (needs `validate-test`, `build-image`) — `.github/scripts/smoke-tests.sh` against the built image
   - `pr-summary` (PR only) — posts a status-table comment, `COVERAGE_THRESHOLD: '95'`
   - `push` (main only, needs the above) — multi-tag GHCR push (`provenance: true`, `sbom: true`), Cosign keyless sign + self-verify

2. **`validate-test.yml`** (reusable) — `make test-ci` (unit+integration+rls, `-race`, `TESTCONTAINERS_RYUK_DISABLED=true`, merged coverage) → coverage-gate at **95%** (`.github/scripts/coverage-gate.sh`; actual merged coverage ~97.7–97.8%) → upload coverage artifact → `go-arch-lint` (Clean Architecture enforcement) → Swagger staleness check → `make test-e2e` (must pass, not part of the coverage gate).

3. **`validate-quality.yml`** (reusable) — private-module creds → `go mod download`/`verify` → reject HTML-escaped operators in workflow files → **custom RLS-hardening grep**: rejects any non-transaction-local `SET app.tenant_id` in Go/SQL source (must go through `set_config(..., true)`/`SET LOCAL`) → `gofmt -l .` → `make tidy` drift check → `make vet` → `make lint` (golangci-lint v2) → `make vuln-check` → Dockerfile base-image digest-pin check.

4. **`changelog-check.yml`** — on PRs touching `internal/**`, `api/**`, `deploy/**`, `cmd/**`: fails unless `CHANGELOG.md` is also modified in the same diff.

5. **`release.yml`** — on `v*.*.*` tag push: `validate-test` → `validate-quality` → `build` (verify tag matches checkout; **verify CHANGELOG entry exists**; cross-compile 5 platform binaries + SHA256) → `docker` (multi-arch build+push, `provenance: mode=max` + SBOM, Trivy CVE scan `exit-code: 1`, Cosign sign+verify, SLSA provenance export) → **`deploy-gate`** (requires `KUBECONFIG_B64`; `helm upgrade --install --wait --atomic`; verifies deployed image digest; health gate — sleeps 120s, queries Prometheus for the 5xx rate, auto-`helm rollback` above 1%) → `publish` (GitHub Release with CHANGELOG-extracted notes, SBOM, provenance, binaries).

6. **`.github/dependabot.yml`** — `gomod`/`docker`/`github-actions`, all weekly; `gomod` uses a private-registry entry keyed by `GO_PRIVATE_TOKEN` to resolve the BCBP module graph.

# Docker / Deployment

**`Dockerfile`** — builder `golang:1.26.6-bookworm` (digest-pinned), sets `GOPRIVATE`/`GONOSUMDB` for `BCBP-SOLUTIONS-FZC-LLC/*`, uses a `go_private_token` **build secret** (a GitHub PAT, used transiently to rewrite git URL insteadOf, never baked into a layer) — the build fails if the secret is missing. `CGO_ENABLED=0`, `-trimpath -ldflags="-s -w -X main.buildVersion=..."`. Runtime: `gcr.io/distroless/static-debian12:nonroot` (digest-pinned) — no shell, bundled CA certs, preconfigured `nonroot` uid/gid 65532. `EXPOSE 8080 9090`. `make pin-base-images` maintains `.docker-digests`; CI rejects any un-pinned `FROM`.

**`docker-compose.yml`** (local dev only) — `postgres` (16-alpine), `valkey` (7-alpine), `floci` (`floci/floci:2.1.0-compat` — SQS only; no SNS/Glue, since this service publishes nothing), `floci-ui` (web console at :4500), `group-mapping` (built locally, depends on the four infra services being healthy; applies its own migrations in-process at startup — no separate `migrate` service).

**`deploy/` directory:**
- `deploy/helm/group-mapping/` — full Helm chart: `deployment`, `service`, `serviceaccount`, `hpa` (CPU/memory always on, optional RPS-based), `pdb` (`minAvailable: 1`), `networkpolicy` (ingress restricted to the gateway namespace + monitoring namespace for `/metrics`), `servicemonitor`+`prometheusrule` (gated on `serviceMonitor.enabled`), `httproute`/`ingress`/`securitypolicy` (Gateway API `HTTPRoute` recommended; classic `Ingress` as fallback; `ingress.enabled: false` by default — normally reached only in-cluster), `secret` (renders from `secretValues` unless `existingSecret` is set). **No CronJob template** — this service has no reconciler binary, no scheduled batch job; the deployment topology is one pod running the HTTP API + in-process SQS consumer together.
- `deploy/monitoring/` — `slo-rules.yml`, `app-alerts.yml`, `prometheus-adapter-rule.yaml` (feeds the optional RPS-based HPA metric).
- `deploy/iam/` — reference IAM policy for IRSA: SQS consume-only on `tenant-lifecycle-groupmap-q` (no SNS/S3/KMS/Glue permissions — this service touches none of those).

**Pod hardening** (`values.yaml`): `runAsNonRoot: true`, uid/gid `65532`, `seccompProfile: RuntimeDefault`, `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`, `capabilities.drop: [ALL]`. `startupProbe`/`livenessProbe` on `/healthz`, `readinessProbe` on `/readyz`.

# Appendix — Error Codes

| Code | Status | Meaning |
|------|--------|---------|
| `invalid_role` | 400 | `role_code = "member"` on a tenant-role mapping — rejected at both the domain layer and the DB `chk_gtrm_no_member` constraint |
| `invalid_request` | 400 | Generic validation/bind/path-param failure |
| `department_not_in_catalog` | 422 | A `department_id` doesn't exist or isn't active in the Catalog Service |
| `catalog_service_unavailable` | 503 | Catalog Service unreachable AND the local `gm:departments` cache is cold — write fails closed |
| `db_unavailable` | 503 | A Postgres connectivity/resource error (SQLSTATE class 08/53/57/58, excluding `query_canceled`) or a closed pool, classified by `wrapConnErr` (`tenanttx.go`) |
| `internal_server_error` | 500 | Any error with no recognized domain code |
| `unauthorized` | 401 | Missing/invalid `RequestContext`, or docs bearer-token gate failure |
| `forbidden` | 403 | Role check or `requireOwnTenant` mismatch |
| `unsupported_media_type` | 415 | Non-`application/json` body on a POST/PUT/PATCH route with `requireJSONContentType` |
| — | 405 | Wrong HTTP verb on a known path (`engine.HandleMethodNotAllowed`) |

`internal/core/domain/errors.go` is the complete and only registry for domain-level codes — no other error-code constants exist under `internal/`.
