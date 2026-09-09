# Database Schema

**Database:** `group_mapping` on PostgreSQL, run in PgBouncer-style transaction-pooling mode.

**Pool configuration** (`cmd/group-mapping/main.go`), matching `iam-user-profile`'s and `iam-org-membership`'s own wiring:
```go
pgCfg, pgWarnings := pgcommon.ConfigFromEnv()  // DATABASE_URL/PG_* — one DSN/pool-sizing implementation
// ... log pgWarnings ...
pgCfg.GUCProvider = pgcommon.GUCSetFromContext
if os.Getenv("PG_BOUNCER_MODE") == "" {
    pgCfg.PGBouncerMode = true  // this service's safe default; library default is false
}
pgCfg.Logger = postgres.NewLoggerAdapter(logger)  // pgcommon v1.2.0+ domain.Logger — see below
pgCfg.Tracer = postgres.NewOTelTracer(ginCfg.ServiceName)  // otel_tracer.go — db.query spans on gincommon's global TracerProvider
pgcommon.NewPool(ctx, pgCfg)
```
`PGBouncerMode: true` forces `platform-pgcommon` to bind RLS GUCs **transaction-locally** (`set_config(..., true)`), never session-wide, so a pooled physical connection can never leak one tenant's GUC into the next transaction — the RLS test suite depends on this. `MaxConns`/`MinConns`/`SlowQueryThreshold` are no longer hardcoded here; they come from `ConfigFromEnv()`'s `PG_MAX_CONNS`/`PG_MIN_CONNS`/`PG_SLOW_QUERY_THRESHOLD` env vars, defaulting to the same values (10/2/200ms) this service previously hardcoded.

**Logger** (`internal/adapter/outbound/postgres/logger_adapter.go`): `pgcommon.Config.Logger` was retyped in v1.2.0 against a public `pkg/domain.Logger` (previously an internal, externally-unimplementable interface) — `LoggerAdapter` wraps this service's own `port.Logger` to satisfy it, so pgcommon's slow-query WARN log now routes through the same Zap-backed sink as everything else, matching both sibling services' identical `LoggerAdapter`.

**GUC for RLS tenant scoping:** `app.tenant_id` (custom GUC).

**Core tables:**

| Table | Purpose | Tenant-scoped | RLS |
|-------|---------|----------------|-----|
| `group_dept_role_mappings` | Group → at most one department-role level per tenant (GDRM-1) | Yes | Yes (`FORCE`) |
| `group_tenant_role_mappings` | Group → tenant-level role | Yes | Yes (`FORCE`) |
| `group_dept_mappings` | Group → one or more departments (GDM-1) | Yes | Yes (`FORCE`) |
| `processed_events` | SQS consumer idempotency ledger | No | No (deliberately — see below) |

## Table shapes

### `group_dept_role_mappings`
```sql
id uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid()
tenant_id uuid NOT NULL
keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> '')
role_code dept_role NOT NULL
record_version bigint NOT NULL DEFAULT 1 CHECK (record_version > 0)
created_at timestamptz NOT NULL DEFAULT now()
updated_at timestamptz NOT NULL DEFAULT now()

CONSTRAINT uq_group_dept_role_mapping UNIQUE (tenant_id, keycloak_group_name)  -- GDRM-1: at most one role per group per tenant
```
Indexes: `idx_gdrm_tenant (tenant_id)`, `idx_gdrm_tenant_group_lower (tenant_id, lower(keycloak_group_name))`. No FKs.

### `group_tenant_role_mappings`
Same shape, `role_code tenant_role NOT NULL`, plus `CONSTRAINT chk_gtrm_no_member CHECK (role_code <> 'member')` — enforced at both the DB layer and the service layer (`ValidateAssignableTenantRole`). `uq_group_tenant_role_mapping UNIQUE (tenant_id, keycloak_group_name)`. Indexes mirror the dept-role table (`idx_gtrm_tenant`, `idx_gtrm_tenant_group_lower`).

### `group_dept_mappings`
```sql
id uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid()
tenant_id uuid NOT NULL
keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> '')
department_id uuid NOT NULL          -- cross-service reference to Catalog Service's departments(id); NO local FK, by design
record_version bigint NOT NULL DEFAULT 1 CHECK (record_version > 0)
created_at timestamptz NOT NULL DEFAULT now()
updated_at timestamptz NOT NULL DEFAULT now()

CONSTRAINT uq_group_dept_mapping UNIQUE (tenant_id, keycloak_group_name, department_id)  -- GDM-1: a group MAY map to multiple departments, so department_id is part of the natural key
```
Indexes: `idx_gdm_tenant`, `idx_gdm_tenant_group_lower`. No FK on `department_id` — it's validated against the Catalog Service over HTTP at write time (GM-4), not enforced by Postgres.

### `processed_events`
```sql
event_id uuid NOT NULL
consumer text NOT NULL
processed_at timestamptz NOT NULL DEFAULT now()

CONSTRAINT processed_events_pkey PRIMARY KEY (event_id, consumer)  -- composite, not a bare UNIQUE(event_id) — future-proofs a second consumer type on this table
```
Index: `idx_processed_events_processed_at (processed_at)` — backs the 8-day retention cleanup sweep. No `event_type`/`expires_at` column; retention is enforced by a batched delete against `processed_at`, not a per-row TTL.

## Enum types

- `dept_role`: `preparator`, `reviewer`, `approver`.
- `tenant_role`: `tenant_owner`, `tenant_admin`, `tender_admin`, `member` (the `member` value exists in the enum for read/query purposes but is rejected by `chk_gtrm_no_member` and by domain validation on write).

## Triggers/functions

`touch_row()` — the only trigger function in this schema:
```sql
BEGIN
    NEW.updated_at := now();
    NEW.record_version := OLD.record_version + 1;
    RETURN NEW;
END;
```
`BEFORE UPDATE ... FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*)` on all three mapping tables (`trg_touch_gdrm`, `trg_touch_gtrm`, `trg_touch_gdm`) — the `WHEN` guard prevents a spurious version bump on a no-op update. **`record_version` is currently a pure audit column** — no write path in this service does an optimistic-locking `WHERE record_version = $n` compare (see `flows-and-concurrency.md`). The dept-role/tenant-role repositories' explicit `UPDATE ... SET role_code = ...` pass (for retained-key/changed-value rows) is the one write path that actually exercises this trigger today.

## Migration

A single migration, `0001_init`, embedded into the binary from
`internal/adapter/outbound/postgres/migrations/` (`//go:embed`) and applied
**in-process at startup** via `platform-pgcommon/pkg/migrate.Runner`
(`postgres.RunMigrations`, called from `cmd/group-mapping/main.go` **before**
`pgcommon.NewPool` opens the runtime app pool — load-bearing, not incidental:
the migration creates the `group_mapping_app` role from scratch, and
`NewPool` eagerly `Ping()`s the pool it opens, so opening the app pool first
would fail on every genuinely fresh database) — matching `iam-user-profile`'s
and `iam-org-membership`'s own wiring. There is no external `golang-migrate`
CLI step; the tracking table is
`pgcommon_migrations` (the runner's own, isolated table — never
`schema_migrations`). The runner acquires a Postgres advisory lock with a
30s `lock_timeout`, so concurrent pods starting during a rolling deploy
serialize on it rather than double-applying.

This service has never been deployed, so the seven incremental migrations
it originally shipped as (`enums`, `touch_row_function`, one per mapping
table, `processed_events`, `app_role`) were squashed into this one before
first deploy. It creates, in order: the `dept_role`/`tenant_role` enums; the
`touch_row()` trigger function; all three mapping tables (each with its
indexes, touch trigger, `ENABLE`/`FORCE ROW LEVEL SECURITY`, `REVOKE ALL
FROM PUBLIC`, and the fail-closed `tenant_isolation` policy using
`NULLIF(...,'')::uuid`); `processed_events` (no RLS, composite PK
`(event_id, consumer)`); and the `group_mapping_app` runtime role with its
grants.

`MigrationDSNFromEnv()` (`internal/adapter/outbound/postgres/dsn.go`) reads
`MIGRATION_DATABASE_URL` — a role with DDL privileges, distinct from (and
more privileged than) `DATABASE_URL`'s runtime `group_mapping_app` role —
falling back to `DSNFromEnv()`/`DATABASE_URL` when unset. It MUST bypass
PgBouncer: the advisory lock is session-scoped and breaks under transaction
pooling.

## RLS mechanics

Identical policy shape on all three mapping tables (verbatim, table name substituted):
```sql
ALTER TABLE group_dept_role_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_dept_role_mappings FORCE ROW LEVEL SECURITY;
REVOKE ALL ON group_dept_role_mappings FROM PUBLIC;

CREATE POLICY tenant_isolation ON group_dept_role_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
```

**GUC injection from Go** (`internal/adapter/outbound/postgres/tenanttx.go`) — the only sanctioned path:
```go
func withTenantTx(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, fn func(ctx context.Context, tx pgx.Tx) error) error {
    ctx = pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID: tenantID.String()})
    return wrapConnErr(pgcommon.RunInTxWithRetryOpts(ctx, pool, pgx.TxOptions{}, writeRetryOpts, fn))
}
```
With `PGBouncerMode: true`, `pgcommon.RunInTxWithRetryOpts` issues `SELECT set_config('app.tenant_id', $1, true)` (transaction-local) right after `BEGIN`, then retries a deadlock (`40P01`) or serialization failure (`40001`) with exponential backoff + jitter (`writeRetryOpts`: 3 attempts, 10ms initial wait, 500ms max, ×2 multiplier, 25% jitter) before giving up. `wrapConnErr` then classifies whatever error comes out: a connectivity/resource SQLSTATE (class 08/53 via pgcommon's `IsConnectionException`/`IsInsufficientResources`, class 57/58 via a local check on `*pgconn.PgError.Code` — deliberately excluding `query_canceled`, which is what `PG_STATEMENT_TIMEOUT` produces on an ordinary slow query, not an outage) or a closed pool (`puddle.ErrClosedPool`) becomes `domain.ErrDBUnavailable` (`503 db_unavailable`); a `*domain.Error` returned by the callback passes straight through; anything else (e.g. a unique-constraint violation) is also passed through unchanged, never defaulted to `db_unavailable`.

**Fail-closed, and why the `NULLIF` wrapper matters:** `current_setting('app.tenant_id', true)` returns NULL if the GUC was never referenced on this connection, but on a **reused pooled connection** Postgres reverts an already-registered custom GUC to `''` (empty string, not NULL) after `COMMIT` — exactly the pattern PgBouncer transaction-pooling connection reuse produces. `NULLIF(current_setting(...), '')` normalizes both the never-set and reverted-to-empty cases to NULL before the `::uuid` cast, so a missing/unbound GUC always evaluates `tenant_id = NULL` — never true — excluding every row on read and rejecting every write, rather than raising an `invalid input syntax for type uuid` error. This hardening (beyond a literal `current_setting(...)::uuid`) was proven necessary by `TestRLS_NoGUCLeakageAcrossPooledConnection` and is called out in the migration's comments.

`processed_events` has **no RLS policy at all**, by design — it's a global idempotency ledger, not tenant data.

## App role / permissions

- `group_mapping_app` — `LOGIN PASSWORD '...' NOBYPASSRLS`, created idempotently (`IF NOT EXISTS`). Grants: `USAGE ON SCHEMA public`, `SELECT, INSERT, UPDATE, DELETE` on all four tables. **No DDL grants, no `TRUNCATE`/`REFERENCES`.**
- **Standing invariant: `group_mapping_app` never has `BYPASSRLS`. No migration may grant it, at any point.** Unlike `iam-user-profile`, this service has **no second BYPASSRLS pool** for cross-tenant reads — it doesn't need one, since its only cross-tenant operation (the offboarding cascade) deletes by an explicitly-supplied `tenant_id`, not by scanning across tenants.
- The migration itself must be run by a role that already has superuser/BYPASSRLS (e.g. the docker-compose `postgres` superuser, or an externally provisioned migrator role, referenced via `MIGRATION_DATABASE_URL`) — provisioned outside this repo's migration set, to avoid the chicken-and-egg problem of a migration creating the very role required to run it.

## Repository implementation notes

All three mapping repositories (`group_dept_role_repository.go`, `group_tenant_role_repository.go`, `group_dept_repository.go`) share the same `ReplaceMappings` shape, one `withTenantTx` call per invocation:

1. `SELECT ... WHERE tenant_id = $1 FOR UPDATE` — locks and loads `current` (this row lock is the concurrency-control mechanism for concurrent PUTs to the same tenant+table; see `flows-and-concurrency.md`).
2. `domain.Reconcile(current, desired, key)` → `toInsert, toDelete`. Key function: `strings.ToLower(m.KeycloakGroupName)` for dept-role/tenant-role; `strings.ToLower(m.KeycloakGroupName) + "\x00" + m.DepartmentID.String()` for dept mappings (natural key includes department, per GDM-1).
3. Bulk `DELETE FROM ... WHERE id = ANY($1::uuid[])` for `toDelete` (skipped if empty). IDs are passed as `[]string` with an explicit `::uuid[]` cast — under `PGBouncerMode`'s SimpleProtocol exec mode, pgx cannot Describe-discover the `uuid[]` element OID for a raw `[]uuid.UUID`, so a `[]string` array-encodes as `text[]` and Postgres casts it.
4. **Dept-role/tenant-role only:** an extra pass — for every `desired` row whose key is retained but whose `RoleCode` differs from the existing row, an explicit `UPDATE ... SET role_code = $1 WHERE id = $2`. `domain.Reconcile` only diffs by key, so without this pass a role-code-only change on an existing group name would be silently dropped (a real bug, fixed — see CHANGELOG). `group_dept_mappings` needs no such step since its key already includes `department_id`.
5. Per-row `INSERT INTO ... VALUES (...)` for each row in `toInsert` (no bulk insert).
6. Re-`SELECT ... WHERE tenant_id = $1 ORDER BY keycloak_group_name` to build the return value — the final tenant state, computed from inside the same transaction that just wrote it.

`DeleteTenantMappings(ctx, tenantID)` (all three repos) — single `DELETE FROM ... WHERE tenant_id = $1` inside `withTenantTx`; used by the offboarding cascade.

`processed_events_repository.go` deliberately does **not** use `withTenantTx` — this table isn't tenant-scoped/RLS-protected, so it uses `pool.WithConn` directly; no GUC is ever bound for it. `IsProcessed`/`MarkProcessed`/`CleanupExpired` are its three methods (see `api-and-events.md`'s Events section for the exact SQL).

**No SQL-side `MERGE`/upsert** — every reconcile diff is computed in Go (`domain.Reconcile`) with bulk `DELETE ... = ANY(...)` for removals and per-row `INSERT`/`UPDATE` for the rest.

## Testcontainers / RLS test setup

`test/testutil/postgres.go`'s `StartPostgres(ctx)`:
- Launches `postgres:16-alpine` via `testcontainers.GenericContainer` (`POSTGRES_DB=group_mapping`), waits for the port then `waitForPing` (polls up to 30s).
- Applies the migration via `postgres.RunMigrations` (the same function `cmd/group-mapping/main.go` calls in production) against an **admin DSN** (superuser role) — no direct `golang-migrate/migrate/v4` dependency in this file anymore.
- Also builds an **app DSN** using the exact `group_mapping_app` dev credentials created by the migration — so RLS tests exercise the same restricted, `NOBYPASSRLS` role production code uses, not a superuser.
- Returns `&PostgresFixture{AdminDSN, AppDSN}` + a `teardown func()`.
- Contains no reference to `PGBouncerMode`/`MinConns`/`MaxConns` itself — it only produces raw DSN strings; the RLS/integration/e2e suites that consume the fixture open their own `pgcommon.Pool` with whatever `PGBouncerMode` they want to exercise.
