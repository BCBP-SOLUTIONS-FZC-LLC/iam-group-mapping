# CLAUDE.md

This file provides guidance to Claude Code when working with the **Group Mapping & JIT Config Service** (`iam-group-mapping`, module `github.com/bcbp/group-mapping-jit-config`), a Go microservice in the IAM subsystem.

## What This Repo Is

`iam-group-mapping` is the **system of record** for three small tenant-scoped Postgres tables — `group_dept_role_mappings`, `group_tenant_role_mappings`, `group_dept_mappings` — that map an IdP (Keycloak) group name to a department/role for a tenant. It answers exactly one question: **"given these IdP group names, what departments/roles do they map to for this tenant?"**

**Key responsibilities:**
- Six tenant-admin `GET`/`PUT` endpoints (GM-1..GM-6) — every `PUT` is a **full-replacement reconcile**: the request body is the complete desired state, and the service computes the minimal insert/delete/update diff.
- One internal, mTLS-only JIT resolution endpoint (GM-I1) — called by other services at login/token-issuance time to resolve a caller's groups into mappings. Served **only** on its own listener, `INTERNAL_HTTP_PORT` (default 8081); `HTTP_PORT` never routes `/internal/*`. Deliberately never cached.
- Consumes exactly three events: `TenantMembershipsPurged` (cascade-deletes a tenant's mappings when it leaves the platform), `DepartmentCatalogChanged` (invalidates the `gm:departments` cache so GM-4 validates against fresh Catalog data — optional, enabled by `CATALOG_SQS_QUEUE_URL`), and `RoleCatalogChanged` (invalidates the `gm:roles:{tenant}` cache so GM-5 validates against fresh Catalog role data — optional, enabled by `CATALOG_ROLES_SQS_QUEUE_URL`).

**Does NOT own:** group *membership* itself (some other service does), authorization decisions (this service only reports what a group maps to; the caller applies it), department data (Catalog Service owns that — this service only validates IDs against it).

**Publishes zero events.** There is no event outbox and no SNS/EventBridge producer anywhere in this codebase (the one outbox table, platform-audit's `pending_audit_entries`, holds Audit Log entries only and is delivered over HTTP, not to the event bus) — this is a deliberate, documented design choice (see `api/asyncapi.yaml`'s top-level description), not an oversight. Do not add one without updating that doc and the AsyncAPI `published` tag.

## Common Commands

```bash
make setup             # Copy .env.example -> .env, install .githooks/pre-commit + pre-push (run once before anything else)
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
make audit-typecheck   # go tool audittypecheck: emitted audit entry types vs Audit Log taxonomy (warnings; CI validate-quality.yml)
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
make trivy             # Build the image (linux/amd64) and Trivy-scan it (CRITICAL/HIGH/UNKNOWN, fixed CVEs only); run automatically by .githooks/pre-push on every `git push`
make install-hooks     # Install .githooks/pre-commit + pre-push into .git/hooks (setup does this too)
make pin-base-images   # Fetch + pin Dockerfile base-image SHA digests, write .docker-digests
make seed              # Load test-data via scripts/seed-master.sh (requires make docker-up + make run first; idempotent)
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

## Claude Code Automations

Configured in `.claude/settings.json` — active for every Claude Code session in this repo:

**Hooks (run automatically on every Edit/Write):**
- `.claude/hooks/guard-invariants.sh` — **PreToolUse** block: rejects edits that CI would fail. Guards: `.env` edits, immutable migrations on main (MIG-1), session-level `SET app.tenant_id` (RLS-6), `database/sql`/pgxpool direct wiring, SQS SDK outside `cmd/group-mapping/` (GM-EVT-1), `outbox.Enqueue` anywhere (zero-event service), adapter imports in `internal/core/` (arch-lint), and `ResolveGroups` cache writes (GM-D3).
- `.claude/hooks/gofmt.sh` — **PostToolUse** auto-format: runs `gofmt -w` on every touched `.go` file so `make fmt-check` never fails on Claude's edits.

**Agent:**
- `.claude/agents/metrics-contract-reviewer.md` — read-only subagent (invoke with `Agent` tool after any metric change). Checks: naming prefix, no direct Prometheus import, inventory completeness, registry mirror, alert/SLO consistency, dashboard expressions, HPA reference, and `metrics_contract_test.go` scrape coverage.

**Skill:**
- `.claude/skills/pre-pr/SKILL.md` — invoke with `/pre-pr` just before `git push`. Runs all 10 local CI gates: `tidy → fmt-check → vet → lint → arch-lint → swag-check → metrics-check → schema-validate → vuln-check → build`.

**Permissions:** `.env` is in `permissions.deny` — Claude Code cannot edit it even when asked.

## Architecture

Clean Architecture / ports & adapters — dependencies point inward; enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`). Layers: `domain` (no internal imports) → `port` (depends on domain) → `service` (depends on domain, port, observability) → `adapter/inbound` and `adapter/outbound` (depend on port, domain, observability). Nothing in `core/` may import `adapter/`.

Four shared platform libraries: `platform-gincommon/v2` v2.13.1 (HTTP middleware, metrics, tracing, logger), `platform-pgcommon/v2` v2.2.1 (pool, RLS GUC, migrations), `platform-events/v2` v2.7.0 (SQS consumer, inbox dedup, DLQ forwarding), `platform-audit` v0.1.4 (Audit Log entries, outbox mode). golangci `depguard` rules enforce: no raw AWS SDK, no `github.com/jackc/*`, no direct OTel/Prometheus/Zap imports in production code.

→ See [architecture-detail.md](architecture-detail.md) for the full directory tree, library API details, and dependency rules.

## Platform Library Rules

- **Events:** all SQS consumption goes through `platform-events/v2`. No event outbox — this service publishes zero events.
- **Audit:** every Audit Log (AL-5) entry goes through `platform-audit` (outbox mode): enqueued into `pending_audit_entries` inside the write's own `withTenantTx` via `postgres.Auditor`, delivered by `auditoutbox.Runner`.
- **Database:** all connections and queries go through `platform-pgcommon/v2`. Use `withTenantTx` for tenant-scoped statements, `pgcommon.Is*` for error classification — never import `github.com/jackc/*` directly.
- **Observability:** all logs/metrics/spans go through `platform-gincommon`. Service metrics use the `iam_group_mapping_` prefix; identity labels (`domain`/`service`/`environment`) are injected centrally — never at a call site. `deploy/monitoring/metrics-inventory.yaml` is the contract; update it alongside any metric change or CI fails.

→ See [library-constraints.md](library-constraints.md) for full details on each platform library and the observability standard.

## Key Files

Critical source files and their non-obvious behaviors: `main.go` (composition root, startup order, shutdown sequence), `config.go` (all env validation, `finalizePgConfig`), `tenanttx.go` (`withTenantTx` — the only sanctioned tenant query path, `wrapConnErr` SQLSTATE mapping), the three repository files (advisory-lock reconcile pattern, UPDATE for retained-but-changed rows), `group_mapping_service.go` (`ResolveGroups` is always live — never cached, GM-D3), `router.go` (two engines, `requireOwnTenant` GM-D9 fix), `pipeline.go` + `dlq.go` (five-layer consumer pipeline, DLQ routing), `readiness.go` (saturated-pool shortcut).

→ See [key-files.md](key-files.md) for full per-file annotations.

## See Also

Detailed reference docs in `.claude/`:
- [Database Schema](database.md) — tables, RLS, pool config, migrations, triggers
- [API, Caching & Events](api-and-events.md) — endpoints, cache keys, two consumed events, AsyncAPI contract
- [Request Flows & Concurrency](flows-and-concurrency.md) — reconcile algorithm, write flows, department validation, JIT resolution, offboarding cascade
- [Operations](operations.md) — security, observability, configuration, CI/CD
- [Development Guide](development-guide.md) — design decisions, extending, workflow, troubleshooting, error codes
- [Architecture Detail](architecture-detail.md) — full directory tree, library APIs, dependency rules
- [Library Constraints](library-constraints.md) — platform library usage rules and observability standard
- [Key Files](key-files.md) — deep-dive annotations for critical source files

Supplementary docs in the repo root:
- **`README.md`** — onboarding, prerequisites, quick-start, local dev setup, API overview
- **`ARCHITECTURE.md`** — detailed architecture narrative (layers, flows, RLS, observability, threat model)
- **`docs/lld/iam-lld-group-mapping-jit-config-service.md`** — the approved Low-Level Design document
