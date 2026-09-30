# Security

## Tenant isolation

- RLS policy on every tenant-scoped table (`group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings`) keyed on `app.tenant_id` GUC, bound transaction-locally by `platform-pgcommon` via `withTenantTx`.
- Runtime DB role `group_mapping_app` is `NOBYPASSRLS` — never granted `BYPASSRLS`, by any migration, ever. Migration `0001_init` creates it `NOLOGIN` with no password (login password provisioned out of band), `RAISE`s if an existing role is `SUPERUSER`/`BYPASSRLS`, and revokes `CREATE` on schema `public` from `PUBLIC`.
- `PG_BOUNCER_MODE=false` is rejected at startup — tenant GUCs are always bound transaction-locally.
- Full detail: `database.md`.

## Trust boundary

- **JWT validation happens upstream**, not in this service. The Helm chart's `ingress.gateway.jwt.providers` configures Envoy Gateway `SecurityPolicy.jwt` with `claimToHeaders` for `x-user-id`/`x-tenant-id`/`x-tenant-roles`; Envoy's `jwt_authn` strips client-supplied copies of those headers before setting them from the verified claim. The chart **fails to render** with `ingress.enabled` and no JWT provider unless `ingress.gateway.allowUnauthenticated=true` (always required for `type: Ingress`).
- **Trusted headers** on the public GM-1..GM-6 group: `X-Tenant-Id`, `X-User-Id`, `X-Tenant-Roles`, parsed by `gincommon.ProtectedMiddlewares` into a `RequestContext`. The internal GM-I1 route explicitly skips `ProtectedMiddlewares` entirely.
- **RBAC:** `requireRoles("tenant_admin", "tenant_owner")` on every GM-1..GM-6 route — anything else is `403 forbidden`.
- **`requireOwnTenant()` (GM-D9 security fix):** rejects `403 forbidden` unless the gateway-verified `rc.TenantID` equals the `:id` path parameter — added specifically to close the gap where a `tenant_admin` of tenant A could read/overwrite tenant B's mappings by naming tenant B's UUID in the URL. This runs *before* the tenant id is ever bound to the RLS GUC.
- **GM-I1 (internal JIT resolution):** served **only** on its own listener, `INTERNAL_HTTP_PORT` (default 8081; `router.InternalHandler()`), never on `HTTP_PORT`. The tenant-admin API trusts gateway identity headers, so on a shared port any caller permitted to reach GM-I1 could also reach `/api/v1` and forge `x-tenant-roles: tenant_owner`; with two ports an L4 NetworkPolicy separates them. No RBAC, no header parsing in-process at all. Enforcement is entirely the mTLS network boundary/mesh policy — application code performs no authorization check here; tenant isolation is enforced by RLS alone once the tenant id from the path is bound to the GUC.
- **Docs-surface auth:** `DocsConfig{Environment, Enabled, AuthToken}`. Docs are active if `Environment != "production"` OR `DOCS_ENABLED=true`. In production, `loadConfig()` refuses `DOCS_ENABLED=true` without `DOCS_AUTH_TOKEN`; with it, every docs route requires `Authorization: Bearer <DOCS_AUTH_TOKEN>` (constant-time compare, 401 otherwise). Every docs response also gets `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, and a CSP header.
- **Request hardening:** `maxBodySize()` caps POST/PUT/PATCH bodies at 1 MiB; `requireJSONContentType()` rejects non-JSON bodies with 415; `engine.HandleMethodNotAllowed = true` returns 405 (not 404) for a wrong verb; `gincommon.TimeoutMiddleware(15s)` bounds the whole request; `http.Server.ReadTimeout: 10s` bounds a trickled body read. `mappings` is required (missing key → 400, max 500 entries); GM-I1 `groups` is required (max 1000).
- **Production credential guard:** `loadConfig()` refuses a production `DATABASE_URL`/`PG_PASSWORD` containing the dev `group_mapping_app_dev_password`. The migration no longer assigns any password; that dev password is set only by `deploy/local/postgres-init/01-app-role.sql` (docker-compose) and the testcontainers fixture.
- **Config typos fail closed:** `ENVIRONMENT` must be one of `dev|development|local|test|staging|production` (a typo like `prod` would otherwise silently disable every production guard); booleans are `strconv.ParseBool`-parsed, invalid → startup error (`MIGRATE_ONLY=1` used to start a full server in the migration Job, `VALKEY_TLS=True` a plaintext connection).
- **Network:** NetworkPolicy splits the ports — `service.httpPort` (8080) only from the gateway namespace, `service.internalPort` (8081, GM-I1 only) only from the explicit `networkPolicy.internalCallers` allowlist (no blanket same-namespace `podSelector: {}`); the chart fails to render with an empty list unless `networkPolicy.allowNoInternalCallers=true`. Ingress/HTTPRoute paths must start with `/api/` (render fails otherwise — never `/`, `/internal`, docs or probes). Egress is per-dependency (`networkPolicy.egress.{dns,postgres,valkey,catalog,otel,aws}.to`; an empty `to` leaves that port open to any destination), DNS to kube-dns only. Istio `mesh.yaml` (both off by default): `AuthorizationPolicy` restricting `/internal/*` on `service.internalPort` to `internalCallerPrincipals` and `/api/*` on `service.httpPort` to `gatewayPrincipals`, and `PeerAuthentication` STRICT (metrics port PERMISSIVE). Under `strictProduction` both are **required** (with non-empty principals) unless `mesh.acknowledgeNoMesh=true` explicitly accepts NetworkPolicy-only protection — GM-I1 has no in-process authorization. `strictProduction` also requires app credentials via `existingSecret` (no `secretValues`).

# Observability

## Metrics (`internal/observability/metrics.go`)

| Metric | Type | Labels | Measures |
|---|---|---|---|
| `group_mapping_writes_total` | Counter | `mapping_type` (`dept_role`\|`tenant_role`\|`dept`), `result` (`success`\|`rejected`\|`canceled`\|`error`) — `rejected` = a 4xx outcome (validation, 403, 409, 422), `canceled` = the client went away (`context.Canceled`), `error` = server-side only, which is all the write SLO counts | GM-2/GM-4/GM-6 reconcile writes |
| `group_mapping_resolution_calls_total` | Counter | `result` (`success`\|`canceled`\|`error`) | GM-I1 JIT resolution calls |
| `group_mapping_tenant_offboarding_cascade_total` | Counter | `result` | Tenant-offboarding cascade-delete operations |
| `group_mapping_cache_hit_ratio` | Gauge | `key` (`gm:departments`\|`gm:mappings`) | Cache hit ratio since process start per cache region, from atomic hit/miss counters fed by `RecordCacheHit(key, hit bool)`. Not pre-initialized — absent until a pod serves its first lookup |
| `group_mapping_cache_requests_total` | Counter | `key`, `result` (`hit`\|`miss`) | Every cache lookup — `rate()` it for a windowed hit ratio with a traffic guard (what the cache-hit alert uses) |
| `group_mapping_unknown_event_acknowledged_total` | Counter | `consumer`, `event_type` | An SQS delivery whose type has no wired handler — acked + `MarkProcessed`d anyway (`dedup.go`'s `ackUnknown`), so redelivery can't storm; sustained nonzero means a producer added a new type |
| `group_mapping_processed_events_duplicates_total` | Counter | `consumer` | An SQS redelivery filtered by the `processed_events` composite-PK check (`dedup.go`'s `skipDuplicate`) |
| `group_mapping_cache_invalidation_failures_total` | Counter | — | A post-commit `gm:mappings` fence write that still failed after its one retry — admin reads may be stale up to the 120s TTL |
| `group_mapping_db_up` | Gauge | — | 1/0 result of `/readyz`'s Postgres check (`cmd/group-mapping/readiness.go`); `GroupMappingDatabaseDown` alerts when no pod has passed it |

All nine are plain `prometheus.CounterVec`/`GaugeVec` collectors registered directly onto `gincommon.MetricsRegisterer()` (`observability.NewMetrics`, called once at startup) — **not** OTel `Meter` instruments funneled through a separate `MeterProvider`; gincommon has no OTel `Meter` API of its own, so this service's business metrics are Prometheus-native from the start. Plus gincommon-provided RED metrics from `ObservabilityMiddlewares`, scraped on the same `/metrics` endpoint: `http_requests_total{method,route,status_class,error_class}`, `http_request_duration_seconds{...}`, `http_request_timeout_total{method,route}` (from the 15s `TimeoutMiddleware`). Plus `pgcommon`/`platform-events` query and consume-side metrics, activated via `pgmetrics.InitWithRegisterer(serviceName, buildVersion, gincommon.MetricsRegisterer())` and `events.InitWithRegisterer(...)` (same registerer) plus `Config.Tracer` in `main.go` — one `/metrics` scrape serves HTTP + business + events + pg collectors together.

## Tracing & logging

- OTel tracing bootstrapped by `gincommon.InitTracing(serviceName, buildVersion, endpoint)` (`cmd/group-mapping/telemetry.go`'s `setupTelemetry`, values already resolved in Go — not `InitTracingFromEnv`'s env-reading convention) over OTLP/gRPC; endpoint must be a bare `host:port`, no scheme — also installs the global W3C propagator.
- Business metrics are Prometheus collectors on gincommon's shared registerer (see Metrics above) — there is no separate OTel `MeterProvider` for app-level instruments; a prior revision that mutated the process's own environment (`os.Setenv`) to feed `InitTracingFromEnv` was replaced with the direct `InitTracing` call above.
- Span sources: gincommon's HTTP server span per request, child spans per service method (`GroupMappingService`/`OffboardingService`/`OffboardingConsumer`), and pgcommon's own `db.query` spans via `Config.Tracer` (`postgres.NewOTelTracer`).
- Logging: one Zap-backed `port.Logger` built via `platform-gincommon/pkg/logger.NewLogger(cfg.Environment)` in `main.go` — dev-console format for `ENVIRONMENT=dev`/`development`/`local`, JSON otherwise — matching `iam-user-profile`'s and `iam-org-membership`'s own wiring. It's passed into every layer (HTTP middleware via `gincommon.Config.Logger`, the SQS consumer via `events.SQSConfig.Logger`, the core services, `catalogclient`) with zero adapter code at any boundary, since `internal/core/port.Logger` (Debug/Info/Warn/Error(msg, map[string]any)) matches gincommon's and platform-events' own Logger shape exactly. `port.SlogStyleLogger` wraps it for call sites written in slog's alternating-key/value style (services, the consumer, catalogclient), attaching the OTel `trace_id` on every `*Context` call. Structured field constants: `LogFieldTraceID="trace_id"`, `LogFieldRequestID="request_id"`, `LogFieldTenantID="tenant_id"`, `LogFieldUserID="user_id"`. Gincommon's `http_request` log line carries `trace_id, request_id, tenant_id, user_id, method, route, status, duration_ms`. No dedicated PII-redaction/scrubbing logic exists — logging here is field-based (IDs, not free-text bodies), which is the implicit mitigation. `gincommon.Shutdown(logger)` (in `telemetry.Shutdown`) flushes the Zap logger's buffered writes and the TracerProvider together on exit.

## Health

- **`/healthz`** — pure liveness, always `200 {"status":"ok"}`, never inspects any dependency.
- **`/readyz`** — gates on **Postgres only** (`503`, `checks.postgres: "error"`). The Postgres check is `dbReadiness` (`readiness.go`): a saturated pool (every connection acquired) that has acquired connections since the previous probe reports ready **without** pinging — `Ping` must acquire a connection, so under login load it waited past the 2s budget on every pod at once and turned a spike into a full outage. A saturated pool with **no** new acquires (hung/blackholed database, leaked connections) gets a real ping and fails. Only real pings set `group_mapping_db_up`, so the shortcut can't mask `GroupMappingDatabaseDown`. Startup additionally runs `postgres.VerifyRuntime`: it refuses a SUPERUSER/BYPASSRLS role or membership, a role owning (or a member of the owner of) a mapping table, RLS not enabled+forced or a missing `tenant_isolation` policy, and a mapping table that is missing (resolved via `to_regclass`, as queries resolve it) or lacks `group_key`. `RunMigrations` checks `group_mapping_app` in Go before the runner starts, so an unsafe role never leaves the migration dirty. The Catalog check reuses the client's refresh path: a successful fetch within 10 minutes (with no failed fetch since) answers with no I/O, otherwise it refreshes; any non-200 (including 401/403) is unhealthy. Valkey and the Catalog Service are soft checks: a failure reports `"degraded"` (overall `status: "degraded"`, still `200`), with results cached 30s so every pod doesn't hit the Catalog on every probe. All three run concurrently under a 2s budget (below the probe's 3s `timeoutSeconds`). Rationale: Valkey is advisory and only GM-4 needs the Catalog — gating on either would pull every pod out at once and take GM-I1 down with it.
- `terminationGracePeriodSeconds: 80` in the Helm chart, covering a documented shutdown budget: 5s preStop sleep (native `lifecycle.preStop.sleep` — the distroless image has no `sleep` binary; needs Kubernetes ≥ 1.30, `Chart.yaml` `kubeVersion`) + 20s HTTP and internal server shutdown (concurrent; `httpShutdownTimeout`, longer than the 15s request timeout so an in-flight request finishes before the pool is drained under it) + metrics server shutdown + up to 35s SQS drain + 10s Postgres pool drain + OTel shutdown.

# Configuration

**Key env vars** (`cmd/group-mapping/config.go` unless noted):

| Variable | Default | Notes |
|---|---|---|
| `HTTP_PORT` | `8080` | Public API server port (GM-1..GM-6, `/healthz`, `/readyz`, docs — never `/internal/*`) |
| `INTERNAL_HTTP_PORT` | `8081` | GM-I1 only (`POST /internal/tenants/:id/group-resolution`). The chart renders it from `service.internalPort` and refuses an explicit `env.INTERNAL_HTTP_PORT` |
| `METRICS_PORT` | `9090` | `/metrics` server, separate port. The three ports must all differ — startup fails otherwise |
| `DATABASE_URL` | — (**required**) | Postgres DSN for the `group_mapping_app` runtime role. Read by `pgcommon.ConfigFromEnv()` in `main.go`, not `config.go` — no explicit "required" check remains; an empty/invalid DSN fails clearly at `pgcommon.NewPool` instead |
| `PG_HOST`/`PG_PORT`/`PG_USER`/`PG_PASSWORD`/`PG_DBNAME`/`PG_SSLMODE` | `localhost`/`5432`/—/—/—/`require` | DSN parts used only when `DATABASE_URL` is unset (`ConfigFromEnv()`) |
| `PG_MAX_CONNS`/`PG_MIN_CONNS`/`PG_SLOW_QUERY_THRESHOLD` | `10`/`2`/`200ms` (Helm sets `20`/`2`; each GM-I1 call holds one connection for one transaction) | Pool sizing + the threshold above which pgcommon logs a query at WARN through `LoggerAdapter` |
| `MIGRATION_DATABASE_URL` | — (falls back to `DATABASE_URL`/`PG_*`) | DSN used to apply migrations (`postgres.RunMigrations`), verbatim — `PG_STATEMENT_TIMEOUT` is never applied to it — must bypass PgBouncer and point at a role with DDL privileges, never `group_mapping_app`. Under the Helm chart it lives only in the migration Job's secret, never in app pods |
| `MIGRATE_ONLY` | `false` | Boolean (`strconv.ParseBool`; invalid fails startup, as for every boolean below). Apply migrations and exit (the Helm migration Job's mode); `CATALOG_SERVICE_BASE_URL`/`SQS_QUEUE_URL` are not required |
| `RUN_MIGRATIONS` | `true` | Migrate in-process at server startup; the chart sets `false` when `migration.enabled` |
| `PG_STATEMENT_TIMEOUT` / `PG_LOCK_TIMEOUT` | `5s` / `3s` | Go durations, applied per transaction via `set_config(..., true)` (`postgres.SetTxTimeouts`) — honored with `DATABASE_URL` and behind PgBouncer. Reconcile-lock timeout expiry → `409 mapping_conflict`. Malformed → startup fails, as does a `PG_LOCK_TIMEOUT` that is `0` or ≥ `PG_STATEMENT_TIMEOUT` (a lock wait must give up before the statement does) |
| `PG_BOUNCER_MODE` | `true` (forced) | Transaction-local RLS GUC binding — required for correct RLS under a pooled connection; deliberately not pgcommon's own `false` default. `main.go` forces it on top of `ConfigFromEnv()`; `config.go` **rejects** `PG_BOUNCER_MODE=false` (and any non-boolean) at startup rather than silently overriding it |
| `VALKEY_ADDR` | `localhost:6379` | Valkey/Redis address |
| `VALKEY_PASSWORD` | `""` | Valkey auth password |
| `VALKEY_USERNAME` | `""` | Valkey ACL user (ElastiCache RBAC); optional `envFromSecret` key |
| `VALKEY_TLS` | `false` | In-transit TLS to Valkey (required by ElastiCache with transit encryption) |
| `CATALOG_SERVICE_BASE_URL` | — (**required**) | Base URL of the Catalog Service (GM-4 department validation) |
| `SQS_QUEUE_URL` | — (**required**) | `tenant-lifecycle-groupmap-q` queue URL |
| `AWS_REGION` | `us-east-1` | Region for the SQS client |
| `CONSUMER_CONCURRENCY` | `4` | `events.WithConcurrency` for the SQS consumer; must be 1..64 (each worker holds a pool connection while its cascade runs) — out of range or non-integer fails startup |
| `WRITE_CONCURRENCY` | `4` | Concurrent tenant-admin writes per process (1..64) — `GroupMappingService.SetWriteConcurrency`; waiters hold no DB connection, so writes can't exhaust the pool GM-I1 needs |
| `VALKEY_ALLOW_NO_AUTH` | `false` | Production requires `VALKEY_PASSWORD` + `VALKEY_TLS=true` (cache poisoning of GM-4 validation / admin reads); `true` opts out |
| `STALE_PURGE_OVERRIDE_EVENT_IDS` | — | Comma-separated event UUIDs the consumer applies despite being older than 8 days (operator override after confirming the tenant was not re-onboarded); malformed UUID fails startup |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `""` | OTLP/gRPC collector endpoint, bare `host:port` |
| `ENVIRONMENT` | `production` | Must be one of `dev`/`development`/`local`/`test`/`staging`/`production` — anything else fails startup. Gates the production-only guards, the docs-surface default, the OTel resource attribute, and the logger's dev-console vs. production-JSON format |
| `DOCS_ENABLED` | `false` | Exposes the docs surface when `ENVIRONMENT=production` (always on otherwise) |
| `DOCS_AUTH_TOKEN` | `""` | In production, required when `DOCS_ENABLED=true`; gates all docs routes behind `Authorization: Bearer <token>` |
| `OTEL_TRACES_SAMPLER_RATIO` | chart: `0.1` | Head sampling ratio (read by gincommon); the chart default dropped from `1` since GM-I1 is on every login path |

Not read by Go code, but present in `.env.example` for infra tooling: `AWS_ENDPOINT_URL` (floci override), `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` (dummy floci creds). `ProcessedEventsCleanupInterval` is hard-coded to `time.Hour` in `main.go`, not env-driven (the first sweep runs at startup after up to 1 minute of jitter). **No `SQS_DLQ_URL` exists** — the DLQ is configured entirely via the source queue's SQS redrive policy, not by this service.

See `.env.example` for the full list.

# CI/CD

GitHub Actions (`.github/workflows/`):

1. **`ci.yml`** — on push/PR to `main`/`master` (paths-ignore `**.md`, `docs/architecture/**`):
   - `validate-test` (reusable `validate-test.yml`) + `validate-quality` (reusable `validate-quality.yml`) in parallel
   - `build-image` — Hadolint → `.dockerignore` check → Buildx build (amd64-only, cache-to/from GHA+registry, `go_private_token` secret), no push
   - `trivy` (needs `validate-test`, `build-image`) — CRITICAL/HIGH/UNKNOWN scan, `exit-code: 1`; SARIF upload; CycloneDX SBOM artifact
   - `smoke` (needs `validate-test`, `build-image`) — `.github/scripts/smoke-tests.sh` against the built image
   - `pr-summary` (PR only) — posts a status-table comment, `COVERAGE_THRESHOLD: '95'`
   - `push` (main only, needs the above) — pushes by digest only (untagged), Trivy-scans that exact digest, then points the tags at the scanned digest (`provenance: true`, `sbom: true`), Cosign keyless sign + self-verify

2. **`validate-test.yml`** (reusable) — `make test-ci` (unit+integration+rls, `-race`, `TESTCONTAINERS_RYUK_DISABLED=true`, merged coverage) → coverage-gate at **95%** (`.github/scripts/coverage-gate.sh`; actual merged coverage ~95.2%) → upload coverage artifact → `go-arch-lint` (Clean Architecture enforcement) → Swagger staleness check → `make test-e2e` (must pass, not part of the coverage gate).

3. **`validate-chart.yml`** (reusable) — `.github/scripts/validate-chart.sh` (also runnable locally): `helm lint` + `helm template` of the default and exposed (ingress+JWT+mesh) configs under `deploy/helm/group-mapping/ci/`, kubeconform `-strict` against a pinned CRD catalog, `promtool check rules`, a drift check that `deploy/monitoring/*.yml` match the rendered PrometheusRule, a check that every alert's `runbook_url` anchor exists in `docs/runbooks.md`, and assertions that all six `fail()` guards fire. `ci.yml`'s summary/push and `release.yml`'s build depend on it.
4. **`validate-quality.yml`** (reusable) — private-module creds → `go mod download`/`verify` → reject HTML-escaped operators in workflow files → **custom RLS-hardening grep**: rejects any non-transaction-local `SET app.tenant_id` in Go/SQL source (must go through `set_config(..., true)`/`SET LOCAL`) → `gofmt -l .` → `make tidy` drift check → `make vet` → `make lint` (golangci-lint v2) → `make vuln-check` (`go tool govulncheck`) → Dockerfile base-image digest-pin check.

5. **`changelog-check.yml`** — on PRs touching `internal/**`, `api/**`, `deploy/**`, `cmd/**`: fails unless `CHANGELOG.md` is also modified in the same diff.

6. **`release.yml`** — on `v*.*.*` tag push: `validate-test` → `validate-quality` → `validate-chart` (all three with `secrets: inherit`) → `build` (verify tag matches checkout; **verify CHANGELOG entry exists**; cross-compile 5 platform binaries + SHA256) → `docker` (multi-arch build **pushed by digest only, untagged** → Trivy CVE scan of that digest `exit-code: 1` → Cosign sign + verify against the exact `github.workflow_ref` identity → SLSA provenance export; refuses up front if the version tag already exists — release tags are immutable) → **`deploy-gate`** (requires `KUBECONFIG_B64`, `K8S_NAMESPACE`, `PROMETHEUS_URL`, and two **pre-provisioned** Secrets named by `vars.APP_EXISTING_SECRET`/`vars.MIGRATION_EXISTING_SECRET` or the overlay — no credential passes through the workflow; the former `RELEASE_DATABASE_URL`/`RELEASE_VALKEY_PASSWORD`/`RELEASE_MIGRATION_DATABASE_URL` paths are gone, and `strictProduction` rejects `secretValues`/`migration.databaseURL`; the mode-600 temp values file carries only the image digest and Secret names; `helm upgrade --install --wait --atomic` with `image.digest` pinned — the chart's pre-upgrade migration Job runs first; fails if the deployed image isn't digest-pinned; health gate — sleeps 120s, queries gincommon's `http_requests_total{status_class="5xx"}` over non-probe traffic, auto-`helm rollback` above 1% or on a failed query; with **no** non-probe traffic in the window it passes with a `::warning::` rather than rolling back; unset `PROMETHEUS_URL` fails unless skipped via the `skip_health_gate` input or `ALLOW_SKIP_HEALTH_GATE=true` var) → **`promote`** (applies `X.Y.Z`/`X.Y`/`X`/`latest` via `docker buildx imagetools create` to the deployed digest only after deploy-gate passes, re-checking that the version tag does not already exist) → `publish` (GitHub Release with CHANGELOG-extracted notes, SBOM, provenance, binaries). All third-party actions across every workflow are pinned to commit SHAs.

7. **`scheduled-security.yml`** — nightly (03:17 UTC) + `workflow_dispatch`: `make vuln-check` on the default branch and Trivy of the released (`latest`) and `main` images, each resolved to its digest first; a HIGH/CRITICAL fixed-upstream finding fails the run, uploads SARIF, and opens/comments on a tracking issue.

8. **`.github/dependabot.yml.disabled`** — **disabled** (renamed so GitHub ignores it). When enabled it runs `gomod`/`docker`/`github-actions` weekly, with a private-registry entry keyed by `GO_PRIVATE_TOKEN` for the BCBP module graph; rename it back to `.github/dependabot.yml` to turn it on.

# Docker / Deployment

**`Dockerfile`** — builder `golang:1.26.6-bookworm` (digest-pinned), sets `GOPRIVATE`/`GONOSUMDB` for `BCBP-SOLUTIONS-FZC-LLC/*`, uses a `go_private_token` **build secret** (a GitHub PAT, used transiently to rewrite git URL insteadOf, never baked into a layer) — the build fails if the secret is missing. `CGO_ENABLED=0`, `-trimpath -ldflags="-s -w -X main.buildVersion=..."`. Runtime: `gcr.io/distroless/static-debian12:nonroot` (digest-pinned) — no shell, bundled CA certs, preconfigured `nonroot` uid/gid 65532. `EXPOSE 8080 8081 9090`. `make pin-base-images` maintains `.docker-digests`; CI rejects any un-pinned `FROM`.

**`docker-compose.yml`** (local dev only) — `postgres` (16-alpine), `valkey` (7-alpine), `floci` (`floci/floci:2.1.0-compat`, host `4568`; only SQS is provisioned — no SNS/Glue, since this service publishes nothing), `floci-ui` (`floci/floci-ui:0.5.0`, web console at http://localhost:4501), `group-mapping` (built locally, depends on the three infra services being healthy; applies its own migrations in-process at startup — no separate `migrate` service).

**`deploy/` directory:**
- `deploy/helm/group-mapping/` — full Helm chart: `deployment`, `service`, `serviceaccount`, `hpa` (CPU always on; memory opt-in via `targetMemoryUtilizationPercentage > 0`, default `0` — Go returns heap lazily, so memory does not track load; optional RPS-based), `pdb` (`maxUnavailable: 1`; `minAvailable` optional and must be below `autoscaling.minReplicas`), `networkpolicy` (see Security — split by `httpPort`/`internalPort`), `mesh` (Istio; required under `strictProduction` unless `mesh.acknowledgeNoMesh`), `servicemonitor`+`prometheusrule` (gated on `serviceMonitor.enabled`), `httproute`/`ingress`/`securitypolicy` (Gateway API `HTTPRoute` recommended; JWT required unless `allowUnauthenticated`; rate limiting rendered as a `BackendTrafficPolicy`; `ingress.enabled: false` by default — normally reached only in-cluster), `secret` (renders from `secretValues` unless `existingSecret` is set; only `DATABASE_URL` required, other keys `optional: true`; `helm.sh/resource-policy: keep` off by default via `secretResourcePolicyKeep`), and **`migration-job`** — a pre-install/pre-upgrade hook Job (`MIGRATE_ONLY=true`, `values.migration.*`, with its own hook ServiceAccount, Secret and NetworkPolicy) so a failed migration fails the release before any pod rolls; app pods then get `RUN_MIGRATIONS=false` and no `MIGRATION_DATABASE_URL`. Scheduling: preferred per-hostname pod anti-affinity plus zone/hostname `topologySpreadConstraints` (`ScheduleAnyway`); `image.digest` pins `repository@digest`. **No CronJob template** — this service has no reconciler binary, no scheduled batch job; the deployment topology is one pod running the HTTP API + in-process SQS consumer together.
- **Production overlay** `deploy/helm/group-mapping/values-production.yaml` — what `release.yml` deploys (override with the `PRODUCTION_VALUES_FILE` repo var). Every environment-specific value is a `REPLACE_ME_*` placeholder (queue/Catalog/Valkey/OTel endpoints, AWS region, IRSA role ARN, migration Secret name, priority class, iam-org-membership caller selector, egress CIDRs/namespaces); the chart refuses to render while any remain. `strictProduction: true` additionally fails on empty egress peers, an inline `migration.databaseURL` (production must use `migration.existingSecret` / `MIGRATION_EXISTING_SECRET`), a missing `existingSecret` or any non-empty `secretValues` entry (app credentials only from a pre-provisioned Secret), a missing mesh `AuthorizationPolicy`+`PeerAuthentication` (unless `mesh.acknowledgeNoMesh`), or an empty `image.digest`. The overlay's `serviceAccount.name` is `group-mapping-jit-config`, matching the IRSA trust subject in `deploy/iam/policy.tf.example`.
- `deploy/monitoring/` — `slo-rules.yml`, `app-alerts.yml` (flat copies generated from `templates/prometheusrule.yaml`, scoped to `job="group-mapping"`), `prometheus-adapter-rule.yaml` (exposes `group_mapping_requests_per_second` for the optional RPS-based HPA metric). SLOs/alerts use gincommon's real `http_request_duration_seconds`/`http_requests_total{route,status_class}`; consumer alerts cover `sqs_receive_errors_total` and CloudWatch-exporter oldest-message age / DLQ depth (`values.alerts.consumer`); the cache-hit alert rates `group_mapping_cache_requests_total` with a traffic guard. `GroupMappingNotReady` and `GroupMappingDatabaseDown` (on `group_mapping_db_up`) cover readiness; `GroupMappingReplicasMissing`'s threshold is templated from `autoscaling.minReplicas`. Two **page** alerts cover the GDPR deletion path: `GroupMappingPurgeMessageMalformed` (platform-events deleted an unparseable message without a DLQ — `events_consumed_total{status="malformed"}`) and `GroupMappingPurgeMessageDeadLettered` (dead-letter handler fired or the Glue decode failed). Every alert's `runbook_url` points at a section of `docs/runbooks.md` (`alerts.runbookBaseURL`).
- `deploy/iam/` — reference IAM policy for IRSA: SQS consume-only on `tenant-lifecycle-groupmap-q` (no SNS/S3/KMS/Glue permissions — this service touches none of those; no CloudWatch Logs either — logs go to stdout for the node log agent).

**Pod hardening** (`values.yaml`): `runAsNonRoot: true`, uid/gid `65532`, `seccompProfile: RuntimeDefault`, `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`, `capabilities.drop: [ALL]`. `startupProbe`/`livenessProbe` on `/healthz`, `readinessProbe` on `/readyz`.

# Appendix — Error Codes

| Code | Status | Meaning |
|------|--------|---------|
| `invalid_role` | 400 | `role_code = "member"` on a tenant-role mapping — rejected at both the domain layer and the DB `chk_gtrm_no_member` constraint |
| `invalid_request` | 400 | Generic validation/bind/path-param failure |
| `department_not_in_catalog` | 422 | A `department_id` doesn't exist or isn't active in the Catalog Service |
| `mapping_conflict` | 409 | Concurrent write to the same tenant+table: `PG_LOCK_TIMEOUT` expired on the reconcile advisory lock (`lockTenantTable`), a residual `23505 unique_violation`, or a `40P01`/`40001` that exhausted the write retries (`wrapConnErr`) — retryable |
| `role_assignment_forbidden` | 403 | A non-`tenant_owner` caller added, changed, or removed a `tenant_owner` group mapping (GM-5) |
| `catalog_service_unavailable` | 503 | Catalog Service unreachable AND the local `gm:departments` cache is cold — write fails closed |
| `db_unavailable` | 503 | A Postgres connectivity/resource error (SQLSTATE class 08/53/57/58, excluding `query_canceled`), a `55P03` lock timeout outside the reconcile lock, or a closed pool (`puddle.ErrClosedPool`, `wrapConnErr` in `tenanttx.go`) |
| `request_timeout` | 503 | A per-transaction `statement_timeout` cancellation (`57014`) or the request deadline expiring (`context.DeadlineExceeded`) — a slow request, distinguishable from `db_unavailable` (same status gincommon's `TimeoutMiddleware` uses) |
| `internal_server_error` | 500 | Any error with no recognized domain code (logged with cause and `trace_id`) |
| `client_closed_request` | 499 | The client canceled the request — debug log only, no 500, kept out of 5xx SLOs |
| `unauthorized` | 401 | Missing/invalid `RequestContext`, or docs bearer-token gate failure |
| `forbidden` | 403 | Role check or `requireOwnTenant` mismatch |
| `unsupported_media_type` | 415 | Non-`application/json` body on a POST/PUT/PATCH route with `requireJSONContentType` |
| `not_found` | 404 | Unknown route (`engine.NoRoute`) |
| `method_not_allowed` | 405 | Known path, wrong verb (`engine.NoMethod`) |
| — | 405 | Wrong HTTP verb on a known path (`engine.HandleMethodNotAllowed`) |

`internal/core/domain/errors.go` is the complete and only registry for domain-level codes — no other error-code constants exist under `internal/`.

## Alert severities and routing

One pageable severity: `page` (pager). `warning` goes to chat, `ticket` to the backlog. The old `critical` severity is retired. `GroupMappingNotReady` suppresses itself while `GroupMappingDatabaseDown`'s or `GroupMappingDown`'s condition holds. The remaining pairs that fire at successive stages of one failure are deduplicated by the Alertmanager inhibit rules in `deploy/monitoring/alertmanager/routing.example.yaml`: cascade→DLQ, and database-down or scrape-down→rate symptoms.

## Release pipeline guards

- `pre-deploy-check.sh` records `PRE_REV` and refuses a downgrade unless `allow_downgrade=true`.
- `release-rollback.sh` rolls back to `PRE_REV`. It is idempotent via `DEPLOYED_REV`, retries transient helm errors, and runs on failure or cancellation.
- The health gate counts sidecar 403s as `istio 403 − app 4xx`, plus flagged 503s, and requires at least 5 errors before rolling back on the 5xx rate.
- CI's single required check is `CI OK`.
- `strictProduction` requires an API route owner, selector labels, and no unauthenticated route.
