# Database Schema

## Database routing — all connections, config and operations through platform-pgcommon

Every database connection, configuration, transaction, error classification, pool
lifecycle event, migration step, and metric goes exclusively through
`platform-pgcommon/v2`. No production file imports `github.com/jackc/*` or
`database/sql` directly. `golangci-lint` depguard rules enforce this:

- `database-through-pgcommon` — bans `github.com/jackc` and `database/sql` in all
  non-test files.
- `database-through-pgcommon-tests` — bans `github.com/jackc/pgx/v5`, `pgxpool`,
  `pgerrcode`, and `database/sql` in test files. Only `pgconn.PgError` and
  `puddle.ErrClosedPool` are allowed in tests, to build driver-error fixtures for
  `wrapConnErr` unit tests.
- `TestDatabaseRoutingCompliance` (`internal/adapter/outbound/postgres/compliance_test.go`)
  closes the loop at unit-test time by parsing imports in every production `.go`
  file under `internal/` and `cmd/`.
- `TestWithTenantTxIsOnlySanctionedPath` (same file) pins that `withTenantTx` is
  the sole caller of `RunInTxWithRetryOpts` and `WithGUCSet`, so no repository can
  bypass the RLS GUC injection.

### Complete routing table

| Operation | pgcommon API | Notes |
|---|---|---|
| **Pool open** | `pgcommon.ConfigFromEnv()` + `pgcommon.NewPool(ctx, cfg)` | One DSN/pool-sizing implementation; matches iam-org-membership / iam-user-profile. `NewPool` eagerly pings — migrations must run first. |
| **Pool config** | `pgcommon.Config{GUCProvider, Logger, Tracer, PGBouncerMode, StatementTimeout, LockTimeout, ...}` | `finalizePgConfig` applies 5s/3s defaults and forces `PGBouncerMode = true`. |
| **GUC injection (RLS)** | `pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID})` | Called only inside `withTenantTx` — the ONLY sanctioned way to run tenant-scoped SQL. |
| **Tenant-scoped transaction** | `pgcommon.RunInTxWithRetryOpts(ctx, pool, opts, retryOpts, fn)` | Called only inside `withTenantTx`. Retries deadlock/serialization failure with backoff+jitter. |
| **Untenant transaction** | `pgcommon.RunInTx(ctx, pool, opts, fn)` | `withPool` — for `processed_events` (no RLS policy). |
| **Statement/lock timeouts** | `pgcommon.Config.StatementTimeout` / `LockTimeout` | pgcommon applies them per-transaction via `SET LOCAL`; 5s / 3s defaults. |
| **Error classification** | `pgcommon.IsUniqueViolation`, `IsDeadlock`, `IsSerializationFailure`, `IsQueryCanceled`, `IsLockNotAvailable`, `IsConnectionException`, `IsInsufficientResources`, `IsOperatorIntervention`, `IsSystemError`, `IsPoolClosed` | All in `wrapConnErr` — this service never inspects a raw pgx / pgconn error. |
| **Pool shutdown** | `pgcommon.Pool.DrainAndClose(ctx)` | Bounded by 10s drain; after HTTP servers and SQS consumer have stopped. |
| **Pool health (readiness)** | `pgcommon.Pool.Health(ctx)` | `dbReadiness` in `cmd/group-mapping/readiness.go`. |
| **Migrations** | `pgmigrate.Runner` from `platform-pgcommon/v2/pkg/migrate` | `postgres.RunMigrations`; embedded SQL; `MIGRATION_DATABASE_URL` bypasses PgBouncer. |
| **DB metrics** | `pgmetrics.InitWithIdentity(pgmetrics.Identity{...}, gincommon.MetricsRegisterer())` | `platform_db_*` families; must run before `NewPool`. |
| **DB query spans** | `observability.NewPgTracer(scope)` → `gincommon.NewSpanTracer` on `pgcommon.Config.Tracer` | `db.query` spans exported via the same OTLP pipeline as HTTP spans. |
| **Slow-query logging** | `pgcommon.Config.Logger` = `postgres.NewLoggerAdapter(logger)` | Routes through the gincommon Zap logger; same sink as all other log output. |

**Database:** `group_mapping` on PostgreSQL, run in PgBouncer-style transaction-pooling mode.

**Pool configuration** (`cmd/group-mapping/main.go`), matching `iam-user-profile`'s and `iam-org-membership`'s own wiring:
```go
pgCfg, pgWarnings := pgcommon.ConfigFromEnv()  // DATABASE_URL/PG_* — one DSN/pool-sizing implementation
finalizePgConfig(&pgCfg, pgWarnings)  // 5s/3s defaults, lock < statement rule, PGBouncerMode = true (forced; library default is false — loadConfig rejects PG_BOUNCER_MODE=false)
pgCfg.GUCProvider = pgcommon.GUCSetFromContext
pgCfg.Logger = postgres.NewLoggerAdapter(logger)  // pgcommon's public pkg/domain.Logger — see below
pgCfg.Tracer = observability.NewPgTracer(ginCfg.ServiceName)  // db.query spans on gincommon's TracerProvider (internal/observability/tracing.go)
pgcommon.NewPool(ctx, pgCfg)  // after initMetrics (pgmetrics.InitWithIdentity) and RunMigrations
```
`PGBouncerMode: true` forces `platform-pgcommon` to bind RLS GUCs **transaction-locally** (`set_config(..., true)`), never session-wide, so a pooled physical connection can never leak one tenant's GUC into the next transaction — the RLS test suite depends on this. An explicit `PG_BOUNCER_MODE=false` (or any value `strconv.ParseBool` rejects) fails startup in `cmd/group-mapping/config.go`, rather than being silently overridden. `MaxConns`/`MinConns`/`SlowQueryThreshold` come from `ConfigFromEnv()`'s `PG_MAX_CONNS`/`PG_MIN_CONNS`/`PG_SLOW_QUERY_THRESHOLD` env vars, defaulting to 10/0/200ms: `finalizePgConfig` resets `MinConns` to 0 when `PG_MIN_CONNS` is unset (NewPool's PgBouncer default — `ConfigFromEnv` had derived 2 before `PGBouncerMode` was forced on), and the chart no longer sets `PG_MIN_CONNS`, leaving the server-side pool to PgBouncer. `pgmetrics.InitWithIdentity` must run before `NewPool` (`initMetrics`), or the pool registers no connection gauges.

**Logger** (`internal/adapter/outbound/postgres/logger_adapter.go`): `pgcommon.Config.Logger` is typed against pgcommon's public `pkg/domain.Logger` — `LoggerAdapter` wraps this service's own `port.Logger` to satisfy it, so pgcommon's slow-query WARN log now routes through the same Zap-backed sink as everything else, matching both sibling services' identical `LoggerAdapter`.

**GUC for RLS tenant scoping:** `app.tenant_id` (custom GUC).

**Core tables:**

| Table | Purpose | Tenant-scoped | RLS |
|-------|---------|----------------|-----|
| `group_dept_role_mappings` | Group → at most one department-role level per tenant (GDRM-1) | Yes | Yes (`FORCE`) |
| `group_tenant_role_mappings` | Group → tenant-level role | Yes | Yes (`FORCE`) |
| `group_dept_mappings` | Group → one or more departments (GDM-1) | Yes | Yes (`FORCE`) |
| `processed_events` | SQS consumer idempotency ledger — schema owned by platform-events' inbox (`inbox.ApplySchema`) | No | No (deliberately — see below) |

## Table shapes

### `group_dept_role_mappings`
```sql
id uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid()
tenant_id uuid NOT NULL
keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> '')
group_key text NOT NULL CHECK (group_key <> '')   -- domain.GroupKey(keycloak_group_name), computed in Go
role_code dept_role NOT NULL
record_version bigint NOT NULL DEFAULT 1 CHECK (record_version > 0)
created_at timestamptz NOT NULL DEFAULT now()
updated_at timestamptz NOT NULL DEFAULT now()
```
`group_key` is the case-folded match key, computed by the application (`domain.GroupKey`: NFC + Unicode case folding via `golang.org/x/text/cases`) — never by Postgres `lower()`, whose result depends on the database's `LC_CTYPE` (a C/POSIX-ctype database folds only ASCII). The stored `keycloak_group_name` keeps the admin's spelling.

Uniqueness (GDRM-1, at most one role per group per tenant, case-insensitive): `uq_gdrm_tenant_group_key UNIQUE INDEX (tenant_id, group_key)` (it also serves GM-I1's `group_key = ANY($2)` lookups and, via its leading `tenant_id`, every tenant-scoped read and the offboarding delete — so there is no separate `tenant_id` index; a case-sensitive `UNIQUE` would let `Admins`/`admins` both be stored). No FKs.

### `group_tenant_role_mappings`
Same shape but with `role_id uuid` instead of a fixed enum (ADR-0009 Option C — dynamic roles). Migration `0003_dynamic_tenant_roles` adds `role_id uuid` (nullable during the backfill window); migration `0004` will enforce `NOT NULL`. The old `role_code tenant_role` column and `chk_gtrm_no_member` CHECK constraint are removed by `0004`. Role ID validity (not-member, not-inactive) is now enforced by the service layer against the `gm:roles` cache (CAT-I3 lookup), not by a DB enum. Uniqueness: `uq_gtrm_tenant_group_key UNIQUE INDEX (tenant_id, group_key)`. Additional index: `idx_gtrm_tenant_role_id (tenant_id, role_id)` for role-scoped reads.

Pre-migration ghost rows (`role_id IS NULL`) are excluded from all SELECT queries via `AND role_id IS NOT NULL` and are deleted at the start of `ReplaceMappings` (inside the advisory lock) to prevent unique-index collisions during the transition window.

### `group_dept_mappings`
```sql
id uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid()
tenant_id uuid NOT NULL
keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> '')
group_key text NOT NULL CHECK (group_key <> '')
department_id uuid NOT NULL          -- cross-service reference to Catalog Service's departments(id); NO local FK, by design
record_version bigint NOT NULL DEFAULT 1 CHECK (record_version > 0)
created_at timestamptz NOT NULL DEFAULT now()
updated_at timestamptz NOT NULL DEFAULT now()
```
Uniqueness (GDM-1 — a group MAY map to multiple departments, so `department_id` is part of the natural key): `uq_gdm_tenant_group_key_dept UNIQUE INDEX (tenant_id, group_key, department_id)` (its leading columns also serve lookups and tenant-scoped reads/deletes). No FK on `department_id` — it's validated against the Catalog Service over HTTP at write time (GM-4), not enforced by Postgres.

### `processed_events`
Owned by platform-events (`pkg/inbox` migration `001_create_processed_events`, applied by `inbox.ApplySchema` with its own `inbox_migrations` tracking table, from `postgres.RunMigrations` **before** `0001_init`, which only grants on it):
```sql
event_id uuid NOT NULL
consumer text NOT NULL
processed_at timestamptz NOT NULL DEFAULT now()

CONSTRAINT processed_events_pkey PRIMARY KEY (event_id, consumer)  -- composite, not a bare UNIQUE(event_id) — future-proofs a second consumer type on this table
```
Index: `idx_processed_events_processed_at (processed_at)` — backs the 8-day retention cleanup sweep. No `event_type`/`expires_at` column; retention is enforced by a batched delete against `processed_at`, not a per-row TTL.

### `pending_audit_entries`
Owned and versioned by platform-audit (`auditoutbox.ApplySchema`, tracked in its own `platform_audit_schema_migrations` table, applied by `postgres.RunMigrations` after the inbox schema and **before** this service's migrations); never vendored, so later library migrations arrive with the library. It is the Audit Log outbox: GM-2/GM-4/GM-5 and the `TenantMembershipsPurged` cascade enqueue one row each inside their own `withTenantTx` (`postgres.Auditor`), and `auditoutbox.Runner` claims, delivers (AL-5) and marks/deletes rows as `group_mapping_audit_drainer`. Parked rows (`failed`/`skew`/`not_admitted`) keep the full entry — group names, actor — until an operator disposes of them (library operator helpers; see `docs/observability/runbooks.md`, "Audit delivery"). This service's `0002_audit_outbox` adds only the RLS, grants and drainer role (see Migrations and RLS mechanics). Not an event outbox: nothing here is published to the event bus.

## Enum types

- `dept_role`: `preparator`, `reviewer`, `approver`.
- `tenant_role`: **dropped by migration `0004_drop_tenant_role_enum`**. The fixed enum (`tenant_owner`, `tenant_admin`, `tender_admin`, `member`) and the `role_code` column it typed, plus `chk_gtrm_no_member`, are removed in `0004`. Role validity is now enforced by the service layer against the `gm:roles` cache (CAT-I3). The enum still exists in the database until `0004` is applied.

## Triggers/functions

`touch_row()` — the only trigger function in this schema:
```sql
BEGIN
    NEW.updated_at := now();
    NEW.record_version := OLD.record_version + 1;
    RETURN NEW;
END;
```
`BEFORE UPDATE ... FOR EACH ROW WHEN (OLD.* IS DISTINCT FROM NEW.*)` on all three mapping tables (`trg_touch_gdrm`, `trg_touch_gtrm`, `trg_touch_gdm`) — the `WHEN` guard prevents a spurious version bump on a no-op update. **`record_version` is currently a pure audit column** — no write path in this service does an optimistic-locking `WHERE record_version = $n` compare (see `flows-and-concurrency.md`). The repositories' batched `UPDATE ... FROM unnest(...)` pass (for retained-key rows whose spelling or, on dept-role/tenant-role, `role_code` changed) is the one write path that actually exercises this trigger today.

## Migrations

Four migrations embedded into the binary from `internal/adapter/outbound/postgres/migrations/` (`//go:embed`) and applied **in-process at startup** via `platform-pgcommon/v2/pkg/migrate.Runner` (`postgres.RunMigrations`, called from `cmd/group-mapping/main.go` — either in the Helm pre-install/pre-upgrade Job (`MIGRATE_ONLY=true`: migrate, then exit) or, when `RUN_MIGRATIONS=true` (the default outside the chart), at server startup **before** `pgcommon.NewPool` opens the runtime app pool — load-bearing, not incidental: the migration creates the `group_mapping_app` role (if absent) on a fresh database, and `NewPool` eagerly `Ping()`s the pool it opens, so opening the app pool first would fail on every genuinely fresh database) — matching `iam-user-profile`'s and `iam-org-membership`'s own wiring. There is no external `golang-migrate` CLI step; the tracking table is `pgcommon_migrations` (the runner's own, isolated table — never `schema_migrations`). The runner acquires a Postgres advisory lock with a 30s `lock_timeout`, so concurrent pods starting during a rolling deploy serialize on it rather than double-applying.

| # | Name | Purpose |
|---|------|---------|
| `0001` | `init` | Creates all three mapping tables, roles, RLS policies, grants, `dept_role` and `tenant_role` enums, the `touch_row()` trigger and indexes. |
| `0002` | `audit_outbox` | RLS, grants and `group_mapping_audit_drainer` role for platform-audit's `pending_audit_entries`. |
| `0003` | `dynamic_tenant_roles` | ADR-0009: adds `role_id uuid` (nullable) + index to `group_tenant_role_mappings`; also adds `role_name text` for enriched responses. Applied before deploy. |
| `0004` | `drop_tenant_role_enum` | ADR-0009 cleanup: drops `chk_gtrm_no_member` CHECK, drops the `role_code` column, enforces `role_id NOT NULL`, drops the `tenant_role` enum. Applied after full backfill confirmation. Down migration drops policies/grants only. |

`RunMigrations` first applies platform-events' inbox schema (`inbox.ApplySchema` — `processed_events`, tracked in `inbox_migrations`, so it never collides with `pgcommon_migrations`), then platform-audit's outbox schema (`auditoutbox.ApplySchema` — `pending_audit_entries`, tracked in `platform_audit_schema_migrations`), then `0001_init`, `0002_audit_outbox`, `0003_dynamic_tenant_roles`, and `0004_drop_tenant_role_enum`.

`0002_audit_outbox` configures the library-owned table and fails loudly
(`RAISE EXCEPTION`) if it is missing, so RLS never arrives later than the
table: `ENABLE` + `FORCE ROW LEVEL SECURITY`, the `tenant_isolation` policy
(the same `NULLIF(current_setting('app.tenant_id', true), '')::uuid`
expression as the mapping tables, plain tenant `WITH CHECK` — this service
writes no platform-wide entries), `REVOKE ALL FROM PUBLIC`, `group_mapping_app`
`SELECT, INSERT`; creates `group_mapping_audit_drainer` `NOLOGIN NOSUPERUSER
NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION` if absent (`RAISE`: it
refuses a drainer that is, or is a member of, a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction), grants it `USAGE` on `public` and
`SELECT, INSERT, UPDATE, DELETE` (`INSERT` for the runner's own purge audit
entries), and adds `audit_drainer_all` (`FOR ALL TO group_mapping_audit_drainer
USING (true) WITH CHECK (true)`). Its down migration drops the policies and
grants only — RLS stays `ENABLE` + `FORCE`d (a table left without its policy
fails closed) — and drops neither the table (the library's) nor the role.

`0001_init` is the pre-deploy squash of seven original incremental
migrations. It creates, in order: the `dept_role`/`tenant_role` enums; the
`touch_row()` trigger function; all three mapping tables (each with its
indexes, touch trigger, `ENABLE`/`FORCE ROW LEVEL SECURITY`, `REVOKE ALL
FROM PUBLIC`, and the fail-closed `tenant_isolation` policy using
`NULLIF(...,'')::uuid`); the `group_mapping_app` runtime role — created
`NOLOGIN NOSUPERUSER NOBYPASSRLS` with **no password** if absent, and a
`RAISE EXCEPTION` if an existing role is `SUPERUSER` or `BYPASSRLS`;
`REVOKE CREATE ON SCHEMA public FROM PUBLIC`; and the app role's grants. The
down migration drops the tables/function/types but deliberately **not** the
role (roles are cluster-wide, its password is provisioned out of band, and it
may hold grants in other databases).

The service has never been deployed, so its own schema changes (such as the
case-insensitive unique indexes above) are still folded into `0001_init`
rather than added as new files (`0002_audit_outbox` is separate because it
configures a library-owned table that must exist first). Once a real environment exists, migrations
become additive only.

`pgcommon.MigrationDSNFromEnv()` reads
`MIGRATION_DATABASE_URL` — a role with DDL privileges, distinct from (and
more privileged than) `DATABASE_URL`'s runtime `group_mapping_app` role —
returned verbatim. `loadConfig` requires it whenever `MIGRATE_ONLY` or
`RUN_MIGRATIONS` is true — there is no fallback to `DATABASE_URL` (see below
for why), and with `migration.enabled=false` the chart fails to render
unless `migration.existingSecret` (or `MIGRATION_DATABASE_URL` in
`envFromSecret`) is set; a `MIGRATION_DATABASE_URL` from `envFromSecret` is
then rendered required (no `optional: true`), so a missing key stops the pod
at container creation (`CreateContainerConfigError`) instead of crash-looping. DSNs carry no timeout option. Timeouts are pgcommon's per-transaction `Config.StatementTimeout`/`LockTimeout`, and the migration runner's own connection never gets them, so a
migration never inherits the 5s request-path `PG_STATEMENT_TIMEOUT`, which
would fail an index build or backfill on a populated table mid-way and leave
the schema dirty. It MUST bypass PgBouncer: the advisory lock is
session-scoped and breaks under transaction pooling.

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
func withTenantTx(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, fn func(ctx context.Context, tx pgcommon.Tx) error) error {
    ctx = pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID: tenantID.String()})
    return wrapConnErr(pgcommon.RunInTxWithRetryOpts(ctx, pool, pgcommon.TxOptions{}, writeRetryOpts, fn))
}
```
(pgcommon's `RunInTx` itself applies `statement_timeout`/`lock_timeout` transaction-locally from `pgcommon.Config.StatementTimeout`/`LockTimeout` — `PG_STATEMENT_TIMEOUT`/`PG_LOCK_TIMEOUT`, service defaults 5s/3s — before the callback runs.)

With `PGBouncerMode: true`, `pgcommon.RunInTxWithRetryOpts` issues `SELECT set_config('app.tenant_id', $1, true)` (transaction-local) right after `BEGIN`, then retries a deadlock (`40P01`) or serialization failure (`40001`) with exponential backoff + jitter (`writeRetryOpts`: 3 attempts, 10ms initial wait, 500ms max, ×2 multiplier, 25% jitter) before giving up. `wrapConnErr` classifies — every check a `pgcommon.Is*`, no pgx/pgconn import — whatever error comes out: a `*domain.Error` returned by the callback passes straight through (this is how `lockTenantTable`'s own `55P03` → `MAPPING_CONFLICT` (`409`) survives); `23505 unique_violation`, or a `40P01`/`40001` that exhausted the retries (sustained contention), becomes `MAPPING_CONFLICT` (`409`); `query_canceled` (57014 — the per-transaction `statement_timeout` firing) or an expired request deadline becomes `REQUEST_TIMEOUT` (`503`); a connectivity/resource/system SQLSTATE (classes 08/53/57/58 via `IsConnectionException`/`IsInsufficientResources`/`IsOperatorIntervention`/`IsSystemError`; `57014` already matched above), any **other** `55P03 lock_not_available` (`IsLockNotAvailable` — a lock wait other than the reconcile lock, e.g. a read behind a migration's `ACCESS EXCLUSIVE` lock, a database-side stall), or a closed pool (`IsPoolClosed`) becomes `domain.ErrDBUnavailable` (`503 DB_UNAVAILABLE`); anything else passes through unchanged, never defaulted to `db_unavailable`.

**Fail-closed, and why the `NULLIF` wrapper matters:** `current_setting('app.tenant_id', true)` returns NULL if the GUC was never referenced on this connection, but on a **reused pooled connection** Postgres reverts an already-registered custom GUC to `''` (empty string, not NULL) after `COMMIT` — exactly the pattern PgBouncer transaction-pooling connection reuse produces. `NULLIF(current_setting(...), '')` normalizes both the never-set and reverted-to-empty cases to NULL before the `::uuid` cast, so a missing/unbound GUC always evaluates `tenant_id = NULL` — never true — excluding every row on read and rejecting every write, rather than raising an `invalid input syntax for type uuid` error. This hardening (beyond a literal `current_setting(...)::uuid`) was proven necessary by `TestRLS_NoGUCLeakageAcrossPooledConnection` and is called out in the migration's comments.

`processed_events` has **no RLS policy at all**, by design — it's a global idempotency ledger, not tenant data.

`pending_audit_entries` is `ENABLE`d + `FORCE`d with the same fail-closed `tenant_isolation` policy (`0002_audit_outbox`): the app role enqueues under the write's own tenant GUC. The drainer role reads across tenants only through its own `audit_drainer_all` policy, never through `BYPASSRLS`.

## App role / permissions

- `group_mapping_app` — created by the migration only if absent, `NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION`, **no password**. The login password is provisioned out of band (`ALTER ROLE group_mapping_app LOGIN PASSWORD '...'` — `docs/runbooks.md`, "Required before the first release"); docker-compose pre-creates it with `LOGIN` + the dev password via `deploy/local/postgres-init/01-app-role.sql` (initdb, first volume init only), and the testcontainers fixture runs the `ALTER ROLE` after migrating. `cmd/group-mapping/config.go` still refuses a production `DATABASE_URL`/`PG_PASSWORD` carrying the dev password. A pre-existing role that is `SUPERUSER` or `BYPASSRLS` makes the migration `RAISE`. The migration also revokes `CREATE` on schema `public` from `PUBLIC`. Grants: `USAGE ON SCHEMA public`, `SELECT, INSERT, UPDATE, DELETE` on all four tables (the three mapping tables plus the inbox's `processed_events`), and `SELECT, INSERT` only on `pending_audit_entries` (`0002_audit_outbox` — enqueue only; it never claims, marks or deletes outbox rows). `cmd/group-mapping/main.go` runs `auditoutbox.CheckEnqueueAccess` on the app pool at startup and refuses to start if the `INSERT` grant is missing (`Enqueue` swallows that permission error so the write commits, which would silently lose every entry). **No DDL grants, no `TRUNCATE`/`REFERENCES`.**
- `group_mapping_audit_drainer` — platform-audit's outbox runner role, on its own pool (`AUDIT_DRAINER_DATABASE_URL`, pool name `audit_drainer`, 2 connections, no tenant GUC). Created by `0002_audit_outbox` `NOLOGIN NOSUPERUSER NOBYPASSRLS` with no password if absent; the migration refuses a drainer that is, or is a member of, a `SUPERUSER`/`BYPASSRLS` role, and any membership between `group_mapping_audit_drainer` and `group_mapping_app` in either direction. Login password provisioned out of band like `group_mapping_app`'s (`docs/runbooks.md`); docker-compose pre-creates it with the dev password via `deploy/local/postgres-init/02-audit-drainer-role.sql`, and `config.go` refuses that password, or a missing `AUDIT_DRAINER_DATABASE_URL`, in production. Grants: `USAGE ON SCHEMA public`, `SELECT, INSERT, UPDATE, DELETE` on `pending_audit_entries` only — no mapping table. `postgres.VerifyDrainerRuntime` (`startup_check.go`) runs in `buildAudit` right after the drainer pool opens, before `NewClient`/`NewRunner`, and refuses to start with `ErrUnsafeDrainerRole` if that role is SUPERUSER/BYPASSRLS, a member of `group_mapping_app` or of such a role, owns `pending_audit_entries`, or has a privilege on a mapping table or `processed_events`; `auditoutbox.NewRunner` then verifies that it sees every tenant's rows. Conversely `VerifyRuntime` refuses an app role that is a member of `group_mapping_audit_drainer`, and checks `pending_audit_entries` too (RLS enabled + forced, `tenant_isolation` the only permissive policy, ownership).
- **Standing invariant: `group_mapping_app` (and `group_mapping_audit_drainer`) never has `BYPASSRLS`. No migration may grant it, at any point.** Unlike `iam-user-profile`, this service has **no BYPASSRLS pool** for cross-tenant reads — the offboarding cascade deletes by an explicitly-supplied `tenant_id`, and the audit runner's cross-tenant drain goes through its own explicit policy on the one table it needs.
- The migration itself must be run by a role that already has superuser/BYPASSRLS (e.g. the docker-compose `postgres` superuser, or an externally provisioned migrator role, referenced via `MIGRATION_DATABASE_URL`) — provisioned outside this repo's migration set, to avoid the chicken-and-egg problem of a migration creating the very role required to run it.

## Repository implementation notes

All three mapping repositories (`group_dept_role_repository.go`, `group_tenant_role_repository.go`, `group_dept_repository.go`) share the same `ReplaceMappings` shape, one `withTenantTx` call per invocation:

1. `lockTenantTable` (`tenanttx.go`) — `SELECT pg_advisory_xact_lock(hashtextextended('<table>:<tenant>', 0))`, then a plain `SELECT ... WHERE tenant_id = $1` to load `current`. The transaction-scoped advisory lock is the concurrency-control mechanism for concurrent PUTs to the same tenant+table (it serializes even a tenant's first PUT, where a row lock would lock nothing); see `flows-and-concurrency.md`.
2. `domain.Reconcile(current, desired, key)` → `toInsert, toDelete`. Key function: `domain.GroupKey(m.KeycloakGroupName)` for dept-role/tenant-role; `domain.GroupKey(m.KeycloakGroupName) + "\x00" + m.DepartmentID.String()` for dept mappings (natural key includes department, per GDM-1).
3. Bulk `DELETE FROM ... WHERE id = ANY($1::uuid[])` for `toDelete` (skipped if empty). IDs are passed as `[]string` with an explicit `::uuid[]` cast — under `PGBouncerMode`'s SimpleProtocol exec mode, pgx cannot Describe-discover the `uuid[]` element OID for a raw `[]uuid.UUID`, so a `[]string` array-encodes as `text[]` and Postgres casts it.
4. One batched `UPDATE ... FROM unnest($1::uuid[], $2::text[], ...)` for every retained-key row whose stored spelling changed (a case-only rename) or — dept-role/tenant-role — whose `RoleCode` differs. `domain.Reconcile` only diffs by key, so without this pass a role-code-only change on an existing group name would be silently dropped (a real bug, fixed — see CHANGELOG).
5. One batched `INSERT INTO ... (tenant_id, keycloak_group_name, group_key, ...) SELECT ... FROM unnest(...)` for all of `toInsert`. Both are single statements (not one per row) because they run while the reconcile lock is held — per-row round trips for a 500-mapping PUT pushed concurrent writers past `lock_timeout` into spurious 409s.
6. Re-`SELECT ... WHERE tenant_id = $1 ORDER BY keycloak_group_name` to build the return value — the final tenant state, computed from inside the same transaction that just wrote it.

Between steps 5 and 6, `Auditor.record` (`audit.go`) enqueues the write's `port.AuditRecord` (from the context) into `pending_audit_entries` on the same transaction — see `flows-and-concurrency.md`. Without `.WithAuditor` (repository-only tests) nothing is recorded.

`TenantPurgeRepository.PurgeTenantMappings(ctx, tenantID)` (`tenant_purge_repository.go`, `port.TenantMappingsPurger`) — the offboarding cascade: ONE `withTenantTx` that, for each table in fixed order, takes the same advisory lock and runs `DELETE FROM ... WHERE tenant_id = $1`, then `Auditor.record` with the per-table counts. `DeleteTenantMappings(ctx, tenantID)` still exists on all three repos (same lock + single `DELETE` in its own `withTenantTx`) but is no longer called by the cascade.

`ResolveGroups(ctx, tenantID, names)` (all three repos) — `WHERE tenant_id = $1 AND group_key = ANY($2::text[])` with the names mapped through `domain.GroupKey`. GM-I1 itself goes through `GroupResolutionRepository.ResolveGroups` (`group_resolution_repository.go`, `port.GroupResolver`), which runs the same three lookups as three statements inside **one** `withTenantTx` — one pooled connection per login instead of three.

platform-events' `inbox.Store` (`pkg/inbox`) does **not** use `withTenantTx` — `processed_events` isn't tenant-scoped/RLS-protected — it runs its own `pgcommon.RunInTx` transactions on the app pool (same per-transaction timeouts; on the consumer path `ctx` carries the event's tenant GUC from platform-events' `HandlerContext`, which is harmless because the table has no RLS policy). `IsProcessed`/`MarkProcessed`/`Prune` are the methods this service uses (see `api-and-events.md`'s Events section for the exact SQL). `withPool` (`tenanttx.go`, a plain `pgcommon.RunInTx` with no GUC) is used only by `VerifyRuntime`'s startup checks.

**No SQL-side `MERGE`/upsert** — every reconcile diff is computed in Go (`domain.Reconcile`) with bulk `DELETE ... = ANY(...)` for removals and one `unnest()`-batched `UPDATE` and `INSERT` each for the rest.

## Testcontainers / RLS test setup

`test/testutil/postgres.go`'s `StartPostgres(ctx)`:
- Launches `postgres:19-alpine` via `testcontainers.GenericContainer` (`POSTGRES_DB=group_mapping`), waits for the port then `waitForPing` (polls up to 30s).
- Applies the migrations via `postgres.RunMigrations` (the same function `cmd/group-mapping/main.go` calls in production — inbox schema, audit outbox schema, then `0001_init` and `0002_audit_outbox`) against an **admin DSN** (superuser role).
- Then `ALTER ROLE group_mapping_app LOGIN PASSWORD 'group_mapping_app_dev_password'` (the migration creates the role `NOLOGIN` with no password) and builds an **app DSN** with those credentials — so RLS tests exercise the same restricted, `NOBYPASSRLS` role production code uses, not a superuser.
- Likewise `ALTER ROLE group_mapping_audit_drainer LOGIN PASSWORD 'group_mapping_audit_drainer_dev_password'`, building a **drainer DSN** for the audit runner tests.
- Returns `&PostgresFixture{AdminDSN, AppDSN, DrainerDSN}` + a `teardown func()`.
- Audit outbox suites using it: `test/rls/audit_outbox_rls_test.go` (cross-tenant insert denied, missing/empty GUC fails closed, no GUC leak across a pooled connection, the drainer reaches only the outbox, app and drainer roles unrelated), `test/integration/audit_roles_test.go` (`VerifyRuntime` outbox drift, membership refusals incl. the migration's, `VerifyDrainerRuntime`, the down migration keeping RLS) and `test/integration/audit_fault_test.go` (an enqueue DB error rolls the write back, purge delete/lock errors, an `ApplySchema` error), besides `test/integration/audit_outbox_test.go`.
- `StartPostgres` itself only produces DSN strings. The package also provides `NewPool(ctx, dsn)` (a `pgcommon.Pool` with `PGBouncerMode: true` and no `GUCProvider`, used for the admin role and by RLS tests that bind `app.tenant_id` themselves), `Exec` and `QueryRowScan` (through `pgcommon.RunInTx`, so test SQL never opens a raw pgxpool); suites may still open their own `pgcommon.Pool` with a `GUCProvider`.
