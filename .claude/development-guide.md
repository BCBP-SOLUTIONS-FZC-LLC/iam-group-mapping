# Key Design Decisions

1. **Full-replacement reconcile, not incremental CRUD** — every `PUT` on GM-2/GM-4/GM-5 is the complete desired state for that tenant + mapping type, diffed via the generic `Reconcile[T any]` algorithm. Simpler client contract (no separate add/remove endpoints) at the cost of requiring the client to always send the full set.

2. **Zero events published** — this service's data changes rarely and is read by callers via GM-I1 at request time, not via event propagation. Adding an outbox/publisher here would be unused complexity; the JIT resolution endpoint exists precisely so consumers never need a locally-cached copy that would require invalidation events.

3. **GM-I1 always live, never cached (GM-D3)** — the internal resolution endpoint feeds login/token-issuance authorization decisions elsewhere; a stale cached answer here is a security-relevant correctness bug, not just a UX one. GM-1/3/6 (tenant-admin reads) accept eventual consistency (120s TTL) because they're operator-facing, not authorization-critical.

4. **Natural-key reconcile, not surrogate-key diffing** — `Reconcile`'s key function embodies each table's uniqueness rule directly (`keycloak_group_name` alone for dept-role/tenant-role; `keycloak_group_name + department_id` for dept mappings), rather than requiring the client to know/send row `id`s. This is also why the retained-but-changed-value case (role_code changes) needs its own explicit pass — see `flows-and-concurrency.md`.

5. **`department_id` has no local FK** — it's a cross-service reference to the Catalog Service's own `departments` table, validated over HTTP at write time (GM-4) rather than by Postgres. A local FK would require this service to replicate Catalog Service's data or accept eventual-consistency FK violations; HTTP validation with cache-aside keeps the boundary honest.

6. **`requireOwnTenant()` as a defense-in-depth layer, not RLS's job** — RLS enforces whatever tenant id the application binds to the GUC; it cannot know whether that tenant id is the *caller's own*. That's an application-layer authorization decision, made explicitly before the GUC is ever bound (GM-D9).

7. **`record_version` is an audit column here, not a concurrency-control mechanism** — unlike `iam-user-profile`, no endpoint in this service does optimistic locking. Concurrent PUTs to the same tenant+table serialize via a `SELECT ... FOR UPDATE` row lock instead. This works because full-replacement reconcile has no meaningful "conflict" to detect beyond "who won the race to write" — last-writer-wins under a lock is the correct semantic for "here is my complete desired state."

8. **Offboarding cascade is three independent transactions, not one** — each `DELETE ... WHERE tenant_id = $1` is individually idempotent, so a crash between table 1 and table 2's delete is safe: redelivery just re-runs all three, and the ones already done are no-ops. A single cross-table transaction would add rollback complexity for no correctness benefit here.

# Extending the Service

- **New mapping type / new PUT endpoint:** add a table + migration (mirror `group_dept_role_mappings`'s RLS/trigger/index pattern exactly — `ENABLE`/`FORCE ROW LEVEL SECURITY`, `REVOKE ALL FROM PUBLIC`, the `NULLIF(current_setting(...),'')::uuid` policy) → domain entity + `Validate()` in `internal/core/domain/` → repository implementing `GetMappings`/`ReplaceMappings`/`ResolveGroups`/`DeleteTenantMappings` (copy `group_dept_role_repository.go`'s shape) → service method → handler → route in `router.go` → swaggo annotations + `make swag`.
- **New cross-service reference needing validation (like GM-4's Catalog Service check):** add a client under `internal/adapter/outbound/`, a `port.CatalogClient`-shaped interface, cache-aside via `internal/core/port/cache.go`, and validate the **whole batch** before any repository call — never per-row, and never allow a partial write on partial validation failure.
- **Changing a reconcile key:** if two rows can share a key but differ in a field that isn't part of the key, you need the retained-but-changed manual `UPDATE` pass (see `group_dept_role_repository.go`/`group_tenant_role_repository.go`) — `Reconcile` alone will silently drop the change. Add a test that specifically submits the same `keycloak_group_name` with only the non-key field changed.
- **New cache key:** add to `internal/adapter/outbound/valkey/cache.go`, add a `CacheKey*` constant to `internal/core/port/metrics.go`, wire invalidation into the write path **after** the transaction commits, never before.
- **Adding a background sweeper:** follow `runProcessedEventsCleanup`'s shape in `main.go` — wire it into the top-level `errgroup`, make it read its interval from config (not hard-coded, unless there's a documented reason like the current one), and make sure the shutdown-waiter goroutine's explicit ordering still makes sense with the new goroutine added.
- **If you're ever asked to publish an event from this service:** stop and confirm that's actually intended — it's a deliberate, documented architectural choice that this service publishes zero events. If genuinely needed, update `api/asyncapi.yaml`'s `published` tag (currently empty, kept only for symmetry), add a real outbox/publisher (there is none today, nothing to extend), and update `api-and-events.md`'s "Publishing — none" section.
- **Replace logger/tracer:** the logger is `internal/core/port.Logger` (Debug/Info/Warn/Error(msg, map[string]any)), matching `platform-gincommon`'s and `platform-events`' own Logger shape exactly — built once via `platform-gincommon/pkg/logger.NewLogger` in `main.go` and threaded through every layer with no adapter code; `port.SlogStyleLogger` wraps it for slog-style call sites. The core layer's `tracer`/`meter` fields stay plain OTel `trace.Tracer`/`metric.Meter`, wired via `gincommon`/`pgcommon`/local `sdkmetric` setup in `cmd/group-mapping/telemetry.go` and `main.go` — there's no `port.Tracer` abstraction, only `port.Logger`.

# Development Workflow

1. **New feature:** write a failing unit test beside the production code (no `test/unit/` dir — unit tests live next to what they test) or in `test/rls/`/`test/integration/` → implement in `internal/core/service/` → wire in the handler → update swaggo annotations + `make swag` → run `make test-rls` if the change touches RLS/tenant-scoped queries.
2. **DB schema change:** hand-write the `NNNN_description.up.sql`/`.down.sql` pair in `internal/adapter/outbound/postgres/migrations/` (no scaffold command — migrations are embedded and applied in-process at startup via `platform-pgcommon/pkg/migrate.Runner`, `postgres.RunMigrations`, matching `iam-user-profile`/`iam-org-membership`; there is no `make migrate-up`) → `make run` (or `make test-rls`/`test-integration`) to apply it and verify → confirm the new/changed table follows the standard RLS pattern (`ENABLE`+`FORCE ROW LEVEL SECURITY`, `REVOKE ALL FROM PUBLIC`, the `NULLIF(...)::uuid` policy) unless it's deliberately global/non-tenant-scoped like `processed_events`.
3. **Cache invalidation change:** update both the cache writer (service method, post-commit) and the read-side cache-aside logic in `valkey/cache.go`; confirm GM-I1 still bypasses the cache entirely if you touch `ResolveGroups`.
4. **Endpoint change:** update swaggo annotations first → `make swag` to regenerate `docs/swagger/` (checked in, `make swag-check` gates drift in CI) → implement handler + tests.
5. **Reconcile-diff change:** any change to a `key` function used with `domain.Reconcile` needs a test proving both "add new row" and "same key, changed non-key field" behave correctly — the latter is the class of bug that shipped once already (see CHANGELOG).
6. **CHANGELOG:** required on every PR touching `internal/**`, `api/**`, `deploy/**`, `cmd/**` — CI's `changelog-check.yml` fails the PR otherwise.

# Troubleshooting

**RLS test failure:** run `make test-rls` in isolation; check that `current_setting('app.tenant_id', true)` normalizes correctly through `NULLIF(...,'')::uuid` rather than raising a cast error, and that `withTenantTx` is actually the code path under test (a repository method bypassing it is a bug, not a test gap).

**A role-code PUT (GM-2/GM-5) returns 200 but the role didn't change:** check whether the desired row's `keycloak_group_name` matches an existing row exactly (case-insensitively) — if so, this is the retained-but-changed-value path; confirm the repository's manual `UPDATE ... SET role_code = ...` pass actually ran (it should, post-fix — see CHANGELOG for the bug this describes).

**GM-4 write fails with `catalog_service_unavailable` (503) even though the department is valid:** the `gm:departments` cache is cold and the Catalog Service call itself is failing/timing out. Check Catalog Service health directly; a warm cache would have let the write through despite a Catalog Service outage, so this specifically means both conditions coincided.

**GM-4 write fails with `department_not_in_catalog` (422) for a department you're sure exists:** check `is_active` in the Catalog Service — an inactive department is treated identically to a missing one by `ValidateDepartments`.

**Concurrent PUT to the same tenant/table appears to hang briefly:** expected — the second transaction is blocked on the first's `SELECT ... FOR UPDATE` lock. If it hangs indefinitely, check for a leaked/long-running transaction (e.g. a test that opened a tx and never committed/rolled back).

**Offboarding cascade re-runs on redelivery:** expected if the consumer crashed between the cascade completing and `MarkProcessed` running — each `DELETE` is idempotent, so redelivery is safe. If you see this happening repeatedly for the *same* event without a crash, check `processed_events` writes aren't failing silently (`MarkProcessed` uses `ON CONFLICT DO NOTHING`, so a genuine insert failure would surface as a returned error from `Handle`, leaving the message on the queue).

**`/readyz` returns 503 and you're not sure which dependency:** check the response body's `checks` object — it reports per-dependency `"ok"`/`"error"` status for Postgres, Valkey, and the Catalog Service individually.

**SQS consumer appears idle:** if `SQS_QUEUE_URL` is empty, `loadConfig()` fails fast at startup — the process won't even start, so "idle consumer" here means something else is wrong (e.g. IAM/network to SQS), not a missing-env-var no-op like some sibling services.

# Design Patterns to Follow

**Adding a new tenant-scoped table.** Always: `ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY` + `REVOKE ALL ON <table> FROM PUBLIC` + the `tenant_isolation` policy with `NULLIF(current_setting('app.tenant_id', true), '')::uuid` on both `USING` and `WITH CHECK`. Do not use a bare `current_setting(...)::uuid` — it raises a cast error instead of failing closed on a reused pooled connection where the GUC reverted to `''`.

**Full-replacement reconcile for a new mapping type.** 1) Lock current state with `SELECT ... FOR UPDATE` inside `withTenantTx`. 2) Call `domain.Reconcile(current, desired, key)`. 3) Bulk-delete `toDelete` via `= ANY($1::uuid[])` with `[]string`-encoded UUIDs (required under `PGBouncerMode`'s SimpleProtocol). 4) If your key doesn't cover every mutable field, add the manual retained-but-changed `UPDATE` pass. 5) Insert `toInsert` per-row. 6) Re-`SELECT` and return the final state — all inside the same transaction.

**Cross-service validation that gates a write (like GM-4).** Validate the *entire* batch before touching the repository — never allow a partially-valid batch to write partially. Fail closed on both "unreachable dependency" (503) and "reachable but invalid" (422) as distinct, distinguishable error codes.

**Cache invalidation.** Always after the write's transaction commits, never before, and always best-effort (log-and-continue on failure, rely on TTL to self-heal). Never let a cache operation fail an otherwise-successful write.

---

# Appendix — Error Codes

See `operations.md`'s Appendix for the full table with HTTP status codes. Quick reference: `invalid_role` (400), `invalid_request` (400), `department_not_in_catalog` (422), `catalog_service_unavailable` (503), `db_unavailable` (503), `internal_server_error` (500). `internal/core/domain/errors.go` is the single source of truth — no other error-code registry exists in this codebase.

---

**Document version:** 1.2 (aligned with platform-pgcommon v1.3.0, platform-gincommon v1.3.0, platform-events v1.4.0; post-GM-D9/GM-D10 hardening pass, LLD contract-conformance fixes, self-migration + shared Zap logger + events.InitWithRegisterer sibling-conformance pass, and a post-implementation production-readiness review — DSN separator fix, structured-SQLSTATE classification, service-name resolution consistency, telemetry env-mutation removal, exact-precision retention pruning)

**Date:** August 2026

**Audience:** Platform engineering, SRE, developers contributing to this service
