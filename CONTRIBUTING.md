# Contributing

This is an internal IAM microservice for the XpertPMS platform. This guide covers development setup, how to extend the service, test requirements, and the PR process.

## Prerequisites

- Go 1.26.10+ (matches `go.mod`)
- Docker (required for PostgreSQL + Valkey integration/RLS tests via `testcontainers-go`, and for floci SQS emulation)
- `golangci-lint`, `swag`, and `govulncheck` are managed as Go tools (`go.mod`'s `tool` directive) — no separate install needed
- Read access to the private `platform-*` modules (`github.com/BCBP-SOLUTIONS-FZC-LLC/*`, fetched over the network — there are no `replace` directives or vendored copies). Locally: `export GOPRIVATE=github.com/BCBP-SOLUTIONS-FZC-LLC/* GONOSUMDB=github.com/BCBP-SOLUTIONS-FZC-LLC/*` plus git credentials for github.com. Docker builds take the token as a BuildKit secret (`docker build --secret id=go_private_token,src=<token-file> .`; CI passes `GO_PRIVATE_TOKEN`) — the Dockerfile fails fast without it

## Development setup

```bash
git clone <this-repo>
cd iam-group-mapping
make setup          # copies .env.example -> .env, installs .githooks/pre-commit
make tidy            # go mod tidy
make docker-up       # start PostgreSQL + Valkey + floci + floci-ui
make lint             # verify the linter passes
make test             # run all tests (requires Docker)
make run              # start the server on HTTP_PORT (8085 via .env.example) — migrations run in-process at startup (RUN_MIGRATIONS defaults to true)
```

To run only unit tests (no Docker required):

```bash
make test-unit
```

`make setup` installs `.githooks/pre-commit`, which runs `make tidy`, `fmt-check`, `vet`, and `lint` before every commit. Re-run `make install-hooks` any time `.githooks/pre-commit` changes.

## Project layout

```
cmd/group-mapping/     ← Composition root — wiring, pool setup, router registration
internal/
  core/domain/        ← Entities, the generic Reconcile[T any] diff algorithm, domain errors (no external deps)
  core/port/          ← Interfaces required by the core (repositories, cache, catalog client, idempotency store)
  core/service/       ← GroupMappingService (GM-1..GM-6, GM-I1) · OffboardingService
  adapter/inbound/
    http/             ← Gin handlers, router, docs surface (Swagger theme, AsyncAPI catalog, landing page)
    consumer/         ← OffboardingConsumer — the service's ONLY event-driven behavior
  adapter/outbound/
    postgres/         ← Repository implementations, all through withTenantTx (platform-pgcommon's RunInTx + WithGUCSet);
                         migrations/ (embedded golang-migrate SQL, applied in-process at startup via pgmigrate.Runner)
    valkey/           ← Cache adapter (go-redis/v9) — gm:departments, gm:mappings:{tenant}:local
    catalogclient/    ← Catalog Service HTTP client (GM-4 department validation)
internal/observability/ ← OTel metrics + shared slog field-name constants
api/asyncapi.yaml       ← AsyncAPI 3.0 events contract (the one consumed event; hand-maintained, source of truth)
docs/swagger/           ← Auto-generated Swagger 2.0 spec (make swag) — the only REST API doc surface
test/                   ← All tests live here, not beside production code, except unit tests
```

**Dependency rule:** `domain` ← `port` ← `service` ← `adapter` ← `cmd`. Nothing in `internal/core/` may import `internal/adapter/`. Enforced in CI by `go-arch-lint` (`.go-arch-lint.yml`).

For full design detail see [ARCHITECTURE.md](ARCHITECTURE.md).

## Extending the service

### Adding a new domain entity or value object

1. Add the type to `internal/core/domain/` — no external imports allowed.
2. Add a `Validate()` method following the existing mapping types' pattern.
3. Add unit tests alongside the new file.

### Adding a new use case (service method)

1. Add the method signature to the relevant interface in `internal/core/port/` if it introduces a new repository or outbound capability.
2. Implement the method in `internal/core/service/`.
3. Add the handler in `internal/adapter/inbound/http/` with a Swaggo annotation block, and wire the route in `router.go`.
4. Add unit tests for the service method; add RLS/integration coverage in `test/rls/` or `test/integration/` if it involves cross-layer behavior.

### Adding a new HTTP endpoint

1. Add the Swaggo annotation comment above the handler function (see existing handlers for the pattern — `@Summary`, `@Tags`, `@Security`, `@Router`, etc.).
2. Register the route in `router.go`.
3. Run `make swag` and commit the updated `docs/swagger/` output.
4. Update the API overview table in `README.md`.

### Adding a new repository migration

Migrations are embedded into the binary from `internal/adapter/outbound/postgres/migrations/` and applied via `platform-pgcommon/v2/pkg/migrate.Runner` (see `cmd/group-mapping/main.go`) — in-process at startup locally, and by the Helm chart's pre-install/pre-upgrade Job (`MIGRATE_ONLY=true`) in deployed environments. There is no separate `make migrate-up`/`migrate-down` step.

1. Add `NNNN_description.up.sql` and `NNNN_description.down.sql` to `internal/adapter/outbound/postgres/migrations/`. **Until the first real deployment, fold schema changes into `0001_init` instead** — the service has never been deployed, so there is no environment holding migration history to preserve. After that, numbering is monotonic (next is `0002`), never reuse, re-order, or squash — migrations become additive only; if one can fail on existing data, document the pre-check query and the dirty-state recovery in its SQL header.
2. Verify: `make docker-up && make run` — the app applies the new migration on startup; check the log for `migrations: applied up to version N`.
3. If the migration adds a tenant-scoped table, it **must** have both `ENABLE ROW LEVEL SECURITY` and `FORCE ROW LEVEL SECURITY`, plus a fail-closed policy using the `NULLIF(current_setting('app.tenant_id', true), '')::uuid` pattern (see `0001_init.up.sql`) — not a bare `current_setting(...)::uuid`, which raises on an empty GUC instead of failing closed.
4. Add or update RLS policy tests in `test/rls/` if the migration touches a tenant-scoped table.
5. Grant only what `group_mapping_app` actually needs (`SELECT, INSERT, UPDATE, DELETE`) — **never** `BYPASSRLS`, and never via `ALTER ROLE` in a migration that also creates the role (see `0001_init.up.sql`'s comment on why the migration/superuser role is provisioned externally, via `MIGRATION_DATABASE_URL`).
6. A plain `CREATE INDEX` blocks writes to the table for its duration. The runner sends each file as one multi-statement query (an implicit transaction), so a `CREATE INDEX CONCURRENTLY` must be the only statement in its own migration file. Use it for any index on a table large enough for the write stall to matter.

### Extending the event consumer

This service is receive-only — it consumes `TenantMembershipsPurged` and publishes nothing. If a new inbound event type is ever needed:

1. Add the payload struct and its unmarshal logic near `internal/adapter/inbound/consumer/offboarding_consumer.go`'s `tenantOffboardedPayload` pattern.
2. Preserve the check-then-mark idempotency order: check `processed_events` before doing any work, mark it processed only after the handler returns `nil`.
3. Update `api/asyncapi.yaml` — it is embedded exactly once, at compile time, by `api/embed.go`, so a rebuild is all that's needed to refresh what's served at `/asyncapi.yaml` and rendered at `/asyncapi`; there is no second copy to sync.
4. This service must **never** start publishing events without a deliberate architectural decision — don't add an outbox or SNS producer as a side effect of an unrelated change.

### Adding a new environment variable

1. Add it to `.env.example` with an inline comment explaining purpose and accepted values.
2. Add it to `config.go`'s `loadConfig`, with a fail-fast check if it's required at startup (append to the `errs` slice — malformed values must fail startup, never silently fall back), plus a case in `cmd/group-mapping/config_test.go`.
3. Update the Environment variables table in `README.md`.

## Testing requirements

| Layer | Location | Docker | Notes |
|---|---|---|---|
| Unit | beside production code | No | Fully isolated; mock all dependencies |
| RLS | `test/rls/` | Yes | Real Postgres via testcontainers; `FORCE ROW LEVEL SECURITY`, fail-closed, and no-GUC-leak-across-pooled-connection cases |
| Integration | `test/integration/` | Yes | Cross-layer (Postgres + Valkey via testcontainers); `hardening_test.go` covers concurrent-PUT serialization, the case-insensitive unique indexes, 409 mapping, `lock_timeout`, and the cache invalidation fence |
| Load | `test/load/` (k6) | No — run manually | `k6-group-mapping.js`: GM-I1 at a configurable rate plus GM-1 reads and GM-2 writes, thresholds = SLO-1. See `test/load/README.md` for the isolated-stack recipe and the recorded baseline |
| E2E | `test/e2e/` | Yes | Full HTTP-stack request flows against a live stack |

All unit tests must pass without Docker (`make test-unit`). RLS, integration, and e2e tests spin up real containers automatically via testcontainers-go.

Run the race detector before submitting a PR (`make ci` does this automatically via `test-ci`):

```bash
make race
```

### Coverage gate

CI enforces a statement-coverage gate of **≥ 95%** on the merged `coverage.out` (unit + integration + rls); actual merged coverage is ~96.0%. The gate lives in `.github/scripts/coverage-gate.sh` and runs as part of the `validate-test` workflow. Ratchet it up over time as coverage genuinely improves; never lower it to make a failing PR pass.

```bash
make cover-func   # per-function summary in terminal
make cover        # HTML report
```

### Testcontainers note

RLS, integration, and e2e tests spin up real Postgres/Valkey containers. Docker must be running.

## Linting

```bash
make lint
```

Add a package doc comment to every new package (see `internal/observability/metrics.go` for the pattern).

## Documentation update checklist

When your change touches a public contract or internal data flow, update the following:

| What changed | Documents to update |
|---|---|
| New HTTP endpoint | `README.md` API overview table · handler Swaggo annotation · run `make swag` |
| Changed request/write flow | `ARCHITECTURE.md` sequence diagram + the matching `docs/architecture/mermaid/*.mmd` source |
| New or renamed package | `ARCHITECTURE.md` layer model + `docs/architecture/mermaid/layer-model.mmd` |
| Changed event contract | `api/asyncapi.yaml` (single source of truth, embedded via `api/embed.go`) · confirm the AsyncAPI catalog renders correctly (`make run`, open `http://localhost:/asyncapi`) |
| Changed REST contract | Update the handler's Swaggo annotation · run `make swag` (there is no hand-maintained OpenAPI spec) |
| New environment variable | `.env.example` (inline comment) · `README.md` Environment variables table · `config.go` |
| New repository migration | `CHANGELOG.md` `[Unreleased]` with a short schema-change description |

## Branch naming

Feature branches follow one of these forms:

- `feat/<short-topic>` — new capability
- `fix/<short-topic>` — bug fix
- `docs/<short-topic>` — documentation-only change
- `chore/<short-topic>` — dependencies, tooling, CI, refactors with no behavioral change

Base new branches off the latest `main`.

## Pull request checklist

- [ ] `make ci` passes locally — runs `tidy` + `fmt-check` + `vet` + `lint` + `test-ci` (which includes `-race`) + `build`, mirroring CI exactly
- [ ] **`make race` passes with zero data races detected**
- [ ] New exported symbols have godoc comments
- [ ] New behavior is covered by tests in the appropriate layer
- [ ] `make swag-check` passes (or `make swag` run and `docs/swagger/` committed) if any handler annotation changed
- [ ] `CHANGELOG.md` `[Unreleased]` section updated
- [ ] Documentation update checklist above reviewed
- [ ] No new cross-tenant data paths — RLS policy tests added or updated in `test/rls/` if applicable
- [ ] No migration grants `group_mapping_app` `BYPASSRLS`

## Commit style

Use a short imperative subject line (≤ 72 chars). Reference the area:

```
fix(rls): normalize empty-string GUC to NULL before the uuid cast
feat(resolution): add case-insensitive group_name matching to GM-I1
feat(swagger): apply BCBP dark theme to the interactive docs surface
docs: update Environment variables table for DOCS_AUTH_TOKEN
test(rls): add no-GUC-leak-across-pooled-connection case
fix(consumer): mark event processed only after cascade succeeds
```

## Deployment

This service is deployed as a containerized microservice via Helm (`deploy/helm/group-mapping/`). Releases are handled via the CI/CD pipeline:

**On push to `main`:**
1. `validate-test` (race detector + ≥ 95% coverage gate + architecture lint + Swagger staleness check + e2e) and `validate-quality` (fmt/tidy/vet/lint/vuln/mod-verify) run in parallel.
2. A digest-pinned, multi-stage Docker image is built.
3. Trivy CVE scan and smoke tests run, gated on the checks above.
4. On success the image is pushed to the registry and signed with Cosign keyless signing.
5. The Helm chart in `deploy/helm/` is applied by the platform CD pipeline. Its pre-install/pre-upgrade migration Job applies migrations before any pod rolls; it needs `migration.existingSecret` (or `migration.databaseURL`) holding the DDL-role DSN.

**On a `v*` tag (release):** validate → build the `group-mapping` binary → Docker (push by digest → Trivy CVE scan → tag the scanned digest → CycloneDX SBOM + Cosign sign + SLSA provenance) → deploy gate (`helm upgrade --atomic` pinned by digest; needs `RELEASE_MIGRATION_DATABASE_URL` or `MIGRATION_EXISTING_SECRET`; post-deploy 5xx gate fails when Prometheus is unset/empty unless explicitly skipped) → GitHub Release with `checksums.txt`.

Notify the platform team if a migration or breaking env-var change requires coordinated rollout — particularly anything touching `app.tenant_id` binding or the `group_mapping_app` role's grants.
