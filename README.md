# group-mapping-jit-config

System of record for `group_dept_role_mappings`, `group_tenant_role_mappings`, and `group_dept_mappings` — the config that maps an IdP (Keycloak) group name to a department/role for a tenant, used to just-in-time (JIT) resolve a caller's groups into department/role assignments at login/token-issuance time.

## Mental model

This service answers one question: **"given these IdP group names, what departments/roles do they map to for this tenant?"** It never stores memberships and never makes an authorization decision itself — another service calls the internal resolution endpoint (GM-I1) and applies the result.

Tenant admins configure the mapping through six `GET`/`PUT` endpoints (GM-1..GM-6). Every `PUT` is a **full-replacement reconcile**: the request body is the complete desired state for that tenant and mapping type, and the service computes the minimal insert/delete diff against what's currently stored — omitting a row deletes it. Re-submitting the same body twice is a no-op the second time.

The service consumes exactly one event, `TenantMembershipsPurged`, to cascade-delete a tenant's mappings when the tenant leaves the platform, and publishes **zero** events — there is no outbox and no SNS/EventBridge producer anywhere in this codebase.

## Why this service exists

Department/role mapping-by-group is configuration that changes rarely but is read on a hot path (every login, via GM-I1) — so it's split out from whatever owns group *membership* itself, cached aggressively (Valkey, cache-aside), and kept small and RLS-isolated per tenant rather than folded into a larger, more general-purpose service.

## API overview

Base path for tenant-admin endpoints: `/api/v1/tenants/{id}/group-mappings`. `{id}` is the tenant UUID. All six require the `tenant_admin` or `owner` role (RBAC via `platform-gincommon`, JWT already validated upstream by the gateway).

### Department-role mappings (GM-1 / GM-2)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/department-roles` | List every `group → role_code` mapping for the tenant (one role per `keycloak_group_name`) |
| `PUT` | `/department-roles` | Full-replacement reconcile. `role_code` ∈ `preparator`, `reviewer`, `approver` |

### Department mappings (GM-3 / GM-4)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/departments` | List every `group → department_id` mapping for the tenant (a group may map to more than one department) |
| `PUT` | `/departments` | Full-replacement reconcile. Every `department_id` (a Catalog Service department UUID) is validated against the Catalog Service (cache-aside, `gm:departments`, 600s TTL) before the write — an inactive or unknown id fails the whole request with `department_not_in_catalog` (422) |

### Tenant-role mappings (GM-5 / GM-6)

| Method | Path | Purpose |
|---|---|---|
| `PUT` | `/tenant-roles` | Full-replacement reconcile. `role_code` ∈ `tenant_owner`, `tenant_admin`, `tender_admin` — **`member` is always rejected** (`invalid_role`, 422): every tenant member already holds it implicitly, so mapping a group to it is meaningless |
| `GET` | `/tenant-roles` | List every `group → tenant_role` mapping for the tenant |

### Internal JIT resolution (GM-I1)

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/internal/tenants/{id}/group-resolution` | mTLS-only, no RBAC (tenant isolation is enforced by RLS alone). Body: `{"groups": [...]}`. Returns the subset of the tenant's configured mappings whose `keycloak_group_name` matches (case-insensitively) one of the supplied names — always a live read, deliberately never cached (see [ARCHITECTURE.md § Cache strategy](ARCHITECTURE.md#cache-strategy)) |

### Infra (unauthenticated)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/healthz` | Liveness — never inspects dependencies |
| `GET` | `/readyz` | Readiness — checks Postgres, Valkey, and the Catalog Service; 503 if any is unreachable |
| `GET` | `/metrics` | Prometheus exposition, on a **separate** port (`METRICS_PORT`, default `9090`) |

### Docs surface

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/`, `/docs` | Landing page linking every doc surface below |
| `GET` | `/swagger/*any` | Interactive Swagger UI (BCBP dark theme), generated from handler annotations via `make swag` — the only REST API doc surface |
| `GET` | `/asyncapi` | Browsable AsyncAPI event catalog (same theme), grouped into Published/Consumed Messages — only Consumed has content (the one event this service consumes) |
| `GET` | `/asyncapi.yaml` | Raw AsyncAPI 3.0 spec |

Outside production the docs surface is always on; in production it's off by default (`DOCS_ENABLED=true` to enable) and optionally gated behind `Authorization: Bearer <DOCS_AUTH_TOKEN>`.

## Input validation

| Field | Rule |
|---|---|
| `keycloak_group_name` | Required, non-empty after trimming |
| `department_id` (GM-3/GM-4 only) | Required, a valid UUID; must also exist and be active in the Catalog Service |
| `role_code` (dept role) | Must be one of `preparator`, `reviewer`, `approver` |
| `role_code` (tenant role) | Must be one of `tenant_owner`, `tenant_admin`, `tender_admin` — `member` is rejected with `invalid_role` |

Domain errors carry a stable `code` (`invalid_role`, `invalid_request`, `department_not_in_catalog`, `catalog_service_unavailable`, `internal_server_error`) alongside a human-readable `message` — see `internal/core/domain/errors.go`.

## Architecture

Clean Architecture / ports & adapters: `internal/core/domain` (entities, the generic `Reconcile[T any]` diff algorithm, domain errors) ← `internal/core/port` (interfaces) ← `internal/core/service` (`GroupMappingService`, `OffboardingService`) ← `internal/adapter/{inbound,outbound}` ← `cmd/group-mapping` (composition root). Enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`).

Full design — request/write/event-consumer flows, RLS + GUC injection, cache strategy, observability, threat model — lives in **[ARCHITECTURE.md](ARCHITECTURE.md)**.

### Storage and messaging

- **PostgreSQL**, three tenant-scoped tables with `FORCE ROW LEVEL SECURITY`, fail-closed on a missing tenant GUC, safe under PgBouncer-style transaction pooling. A fourth table, `processed_events`, is a global (non-tenant-scoped) idempotency ledger with no RLS policy.
- **Valkey**, cache-aside for the tenant-admin read snapshot backing GM-1/GM-3/GM-6 (`gm:mappings:{tenant}:local`, 120s TTL — GM-I1's JIT resolution deliberately never reads or populates this) and the Catalog Service's department list (`gm:departments`, 600s TTL).
- **AWS SQS**, receive-only: consumes `TenantMembershipsPurged` from `tenant-lifecycle-groupmap-q`; a DLQ (`tenant-lifecycle-groupmap-q-dlq`, `maxReceiveCount=5`, 8-day retention) catches messages that fail repeatedly.
- **Catalog Service**, HTTP, for GM-4 department validation only.

### Shared library dependencies

Real private `github.com/BCBP-SOLUTIONS-FZC-LLC` Go modules: `platform-gincommon` (tenant identity/RBAC, the full HTTP observability bundle — panic recovery, request-id, OTel tracing, Prometheus `http_*` metrics, structured request logging — via `gincommon.ObservabilityMiddlewares`, tracing SDK bootstrap via `gincommon.InitTracing`, and the shared Zap-backed logger via `pkg/logger.NewLogger`, threaded through every layer of this service), `platform-pgcommon` (`ConfigFromEnv`/`NewPool` for DSN assembly and pool config, `RunInTx`/`WithGUCSet` — the only way any tenant-scoped query binds `app.tenant_id`, wrapped by `internal/adapter/outbound/postgres.withTenantTx` — per-query OTel spans/metrics via `Config.Tracer`, slow-query logging via `Config.Logger`, and `pkg/migrate.Runner` for this service's own embedded, in-process-at-startup schema migration), `platform-events` (SQS consumer framework — `pkg/events`, plus `events.Init` for its own consume-side Prometheus metrics; no outbox usage — this service publishes zero events). `go mod download` needs read access to that private org (see `.github/dependabot.yml` and the Dockerfile's `go_private_token` build secret).

## Local development

### Prerequisites

- Go 1.26.6+ (matches `go.mod`)
- Docker (required for Postgres/Valkey integration+RLS tests via `testcontainers-go`, and for LocalStack SQS emulation)
- `golangci-lint`, `swag`, and `govulncheck` are managed as Go tools — no separate install needed

### Setup

```bash
git clone <this-repo>
cd iam-group-mapping
make setup       # copies .env.example -> .env, installs .githooks/pre-commit
make docker-up   # start PostgreSQL + Valkey + LocalStack
make run          # start the service on :8080 (sources .env automatically;
                  # migrations run in-process at startup, see "Migrations" below)
```

### Common commands

Run `make help` for the full, current list. The most-used ones:

```bash
make test-unit         # unit tests only, no Docker required
make test              # unit + integration + rls, in parallel (requires Docker)
make race               # all suites with -race (requires Docker)
make lint               # golangci-lint (via go tool)
make ci                 # tidy + fmt-check + vet + lint + test-ci + build — mirrors CI
make swag                # regenerate docs/swagger/ from handler annotations
make docs-serve          # run the service and print every doc URL
```

### Calling the API locally

```bash
# After make docker-up and make run:
curl -H "X-Tenant-Id: <tenant-uuid>" -H "X-User-Id: <user-uuid>" -H "X-Roles: tenant_admin" \
  http://localhost:8080/api/v1/tenants/<tenant-uuid>/group-mappings/department-roles

curl -X PUT -H "X-Tenant-Id: <tenant-uuid>" -H "X-User-Id: <user-uuid>" -H "X-Roles: tenant_admin" \
  -H "Content-Type: application/json" \
  -d '{"mappings":[{"keycloak_group_name":"finance-approvers","role_code":"approver"}]}' \
  http://localhost:8080/api/v1/tenants/<tenant-uuid>/group-mappings/department-roles
```

## Testing

| Layer | Location | Docker | Notes |
|---|---|---|---|
| Unit | beside production code | No | Fully isolated; mock all dependencies |
| RLS | `test/rls/` | Yes | Real Postgres via testcontainers; covers `FORCE ROW LEVEL SECURITY`, fail-closed, and no-GUC-leak-across-pooled-connection cases |
| Integration | `test/integration/` | Yes | Cross-layer (Postgres + Valkey via testcontainers) |
| E2E | `test/e2e/` | Yes | Full HTTP-stack request flows |

CI enforces a statement-coverage gate of **≥ 95%** on the merged `coverage.out` (`.github/scripts/coverage-gate.sh`, matching the sibling `iam-org-membership` service's convention) — actual merged coverage is 97.5%; ratchet the gate up over time, never down.

```bash
make race         # unit + integration + rls with -race, in parallel
make cover-func    # per-function coverage summary
```

## Environment variables

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `HTTP_PORT` | No | `8080` | REST API port |
| `METRICS_PORT` | No | `9090` | `/metrics` port, separate from `HTTP_PORT` |
| `DATABASE_URL` | Yes | — | Runtime app-role DSN (`group_mapping_app`, `NOBYPASSRLS`); overrides the individual `PG_*` vars below. Parsed by `platform-pgcommon.ConfigFromEnv()`, not this service's own code |
| `PG_HOST` / `PG_PORT` / `PG_USER` / `PG_PASSWORD` / `PG_DBNAME` / `PG_SSLMODE` | No | `localhost` / `5432` / — / — / — / `require` | DSN parts used only when `DATABASE_URL` is unset |
| `PG_MAX_CONNS` / `PG_MIN_CONNS` | No | `10` / `2` | Pool sizing (LLD §3.3.2) |
| `PG_SLOW_QUERY_THRESHOLD` | No | `200ms` | Queries slower than this are logged at WARN through the same Zap-backed logger as everything else |
| `PG_BOUNCER_MODE` | No | `true` (this service's default; the library's own default is `false`) | Transaction-local vs. session-scoped RLS GUC binding — see `cmd/group-mapping/main.go` |
| `MIGRATION_DATABASE_URL` | No (falls back to `DATABASE_URL`/`PG_*`) | — | DSN for the schema migrations this service applies to itself at startup (`internal/adapter/outbound/postgres`, via `platform-pgcommon/pkg/migrate.Runner`). Must bypass PgBouncer (session-scoped advisory lock) and point at a role with DDL privileges — never the runtime `group_mapping_app` role |
| `VALKEY_ADDR` | No | `localhost:6379` | Valkey/Redis address |
| `VALKEY_PASSWORD` | No | — | Valkey auth |
| `CATALOG_SERVICE_BASE_URL` | Yes | — | Catalog Service base URL (GM-4 department validation) |
| `SQS_QUEUE_URL` | Yes | — | `tenant-lifecycle-groupmap-q` URL |
| `AWS_REGION` | No | `us-east-1` | AWS region for the SQS client |
| `AWS_ENDPOINT_URL` | No | — | Override for LocalStack in local dev |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | No | — | Static creds for LocalStack; production uses IRSA (see `deploy/iam/`) |
| `CONSUMER_CONCURRENCY` | No | `4` | SQS consumer goroutine concurrency |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | No | — | OTLP/gRPC trace export target (bare `host:port`, no scheme); metrics are scraped via Prometheus, not exported here |
| `OTEL_EXPORTER_OTLP_INSECURE` | No | `false` outside `APP_ENV=dev` | Set `true` for a plaintext (non-TLS) collector |
| `OTEL_TRACES_SAMPLER_RATIO` | No | `0.1` outside `APP_ENV=dev` | Trace sampling ratio in `[0,1]`; this service sets `1` to preserve always-sample |
| `ENVIRONMENT` | No | `production` | Gates the docs surface (anything other than `production` always enables it) and selects the logger's dev-console vs. production-JSON format (`dev`/`development`/`local` → console) |
| `DOCS_ENABLED` | No | `false` | Force-enable the docs surface in production |
| `DOCS_AUTH_TOKEN` | No | — | If set (and `ENVIRONMENT=production`), the docs surface requires `Authorization: Bearer <token>` |

See [`.env.example`](.env.example) for the full, current list with local-dev defaults.

## Security

- **Row-Level Security** on all three mapping tables, `FORCE`d, fail-closed on a missing tenant GUC — see [ARCHITECTURE.md § Row-Level Security](ARCHITECTURE.md#row-level-security-rls-and-guc-injection).
- **`group_mapping_app`** (the runtime role) is `NOBYPASSRLS` and only ever granted `SELECT, INSERT, UPDATE, DELETE` — never `BYPASSRLS`, never DDL.
- **`member` cannot be assigned via a group mapping** — enforced at the domain layer before any DB call, so it can't be bypassed by a repository bug.
- **GM-I1 is mTLS-only** — no RBAC check in-process; the network boundary (service mesh / mTLS) is the control.
- **Docs surface** carries CSP, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff` on every response, and is off by default in production.
- **Dependency scanning**: `govulncheck` (`make vuln-check`), Trivy CVE scan in CI, Dependabot on the root module (including the private `platform-*` modules, via the `github-bcbp` registry credential).

## CI

- **`validate-quality.yml`** — fmt/tidy/vet/lint/vuln/mod-verify.
- **`validate-test.yml`** — race detector (unit · integration · rls) + coverage gate (≥ 70%) + architecture lint + Swagger staleness check + end-to-end tests.
- **`ci.yml`** — orchestrates the above on every push/PR, then builds and pushes a multi-stage, digest-pinned Docker image on `main`.
- **`release.yml`** — on a `v*` tag: build binary, Docker image (Trivy CVE scan + CycloneDX SBOM + Cosign keyless signing + SLSA provenance), GitHub Release.
- **`changelog-check.yml`** — requires a `[Unreleased]` entry in `CHANGELOG.md` for any PR touching `cmd/`, `internal/`, `api/`, or `deploy/`.

## Docker

```bash
make docker-up     # start Postgres + Valkey + LocalStack
make build           # compile bin/group-mapping
make run             # run against the local stack, sourcing .env (migrations run in-process at startup)
```

The bundled `docker-compose.yml` also has a `group-mapping` service for running the whole stack containerized:

```bash
make compose-up     # start everything, including the service itself
make compose-down    # stop and remove containers + volumes
```

| Service | Host port | Purpose |
|---|---|---|
| `postgres` | `5432` | PostgreSQL 16 |
| `valkey` | `6379` | Valkey 7 |
| `localstack` | `4568` (container `4566`) | SQS emulation only — no SNS, since this service publishes zero events |
| `group-mapping` | `8080` (HTTP), `9090` (metrics) | The service itself, via `compose-up` |

## Out of scope

- **Group membership itself** — owned by a different service; this one only maps *group names* to *department/role*, never resolves who is *in* a group.
- **Authorization decisions** — this service answers "what does this group map to," not "is this user allowed to do X." That decision is made by the caller of GM-I1.
- **Publishing events** — deliberately zero. If a future requirement needs this service to publish, that's a new architectural component (outbox, SNS producer, Glue schema registration), not an extension of the existing SQS-only consumer.

## See also

- [ARCHITECTURE.md](ARCHITECTURE.md) — internal design, request/write/event flows, RLS, observability, threat model
- [CONTRIBUTING.md](CONTRIBUTING.md) — development setup, extending the service, testing requirements, PR checklist
- [CHANGELOG.md](CHANGELOG.md) — Keep a Changelog
- [docs/architecture/](docs/architecture/README.md) — Mermaid diagram sources

## License / ownership

Internal BCBP Solutions IAM microservice. Owned by `@BCBP-SOLUTIONS-FZC-LLC/iam-team` — see [`.github/CODEOWNERS`](.github/CODEOWNERS) for area-specific ownership (event contract, migrations, `deploy/`).
