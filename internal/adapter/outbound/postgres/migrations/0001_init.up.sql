-- Single init migration. This service has not been deployed anywhere yet,
-- so there is no environment with prior migrations applied to preserve
-- history for — the previously incremental 0001..0007 migrations were
-- squashed into this one before first deploy.

CREATE TYPE dept_role AS ENUM (
    'preparator',
    'reviewer',
    'approver'
);

CREATE TYPE tenant_role AS ENUM (
    'tenant_owner',
    'tenant_admin',
    'tender_admin',
    'member'
);

-- touch_row() is installed as a BEFORE UPDATE ... FOR EACH ROW trigger,
-- guarded by "WHEN (OLD.* IS DISTINCT FROM NEW.*)" on every mapping table,
-- so it only fires when the row actually changed.
CREATE OR REPLACE FUNCTION touch_row()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.updated_at := now();
    NEW.record_version := OLD.record_version + 1;
    RETURN NEW;
END;
$$;

-- GDRM-1 (LLD §4.2.1): a group maps to at most one department-role level
-- per tenant — there is deliberately no department column on this table.
CREATE TABLE group_dept_role_mappings (
    id                  uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id           uuid NOT NULL,
    keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> ''),
    -- Case-folded match key, computed by the application
    -- (domain.GroupKey: NFC + Unicode case folding) — never by lower(), whose
    -- result depends on the database's LC_CTYPE (a C/POSIX-ctype database
    -- folds only ASCII). One Go function is the single case-folding
    -- authority for uniqueness, reconcile, and GM-I1 lookups alike.
    group_key           text NOT NULL CHECK (group_key <> ''),
    role_code           dept_role NOT NULL,
    record_version      bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT group_dept_role_mappings_record_version_positive
        CHECK (record_version > 0)
);

-- Uniqueness is case-insensitive (on group_key): GM-I1 resolution and the
-- reconcile diff both compare group names case-insensitively, so "Admins"
-- and "admins" are the same group. A case-sensitive UNIQUE would let both be
-- stored — one group resolving to two roles — and the reconcile map would
-- then shadow one of the two rows so no later PUT could ever delete it. The
-- same index backs GM-I1's lookups and, through its leading tenant_id
-- column, every tenant-scoped read and the offboarding delete (so no
-- separate tenant_id index).
CREATE UNIQUE INDEX uq_gdrm_tenant_group_key
    ON group_dept_role_mappings (tenant_id, group_key);

CREATE TRIGGER trg_touch_gdrm
    BEFORE UPDATE ON group_dept_role_mappings
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION touch_row();

ALTER TABLE group_dept_role_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_dept_role_mappings FORCE ROW LEVEL SECURITY;
REVOKE ALL ON group_dept_role_mappings FROM PUBLIC;

-- Fail closed: current_setting(..., true) returns NULL the first time a
-- session ever references app.tenant_id without having bound it, but
-- Postgres registers a session-level placeholder for unrecognized custom
-- GUCs on first use, defaulting to '' (empty string) rather than NULL for
-- every later transaction on that same connection that also forgets to
-- bind it — exactly the connection-reuse pattern PgBouncer's transaction
-- pooling mode produces. NULLIF(...,'') normalizes both the never-set and
-- reverted-to-empty cases to NULL before the ::uuid cast, so a missing GUC
-- always compares as "tenant_id = NULL" (never true, every row excluded /
-- every write rejected) instead of raising an "invalid input syntax for
-- type uuid" error on the bare '' value. (Hardening beyond the LLD's
-- literal current_setting(...)::uuid — proven necessary by
-- TestRLS_NoGUCLeakageAcrossPooledConnection.) The same pattern is used by
-- every tenant-scoped policy below.
CREATE POLICY tenant_isolation ON group_dept_role_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

CREATE TABLE group_tenant_role_mappings (
    id                  uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id           uuid NOT NULL,
    keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> ''),
    -- Case-folded match key, computed by the application
    -- (domain.GroupKey: NFC + Unicode case folding) — never by lower(), whose
    -- result depends on the database's LC_CTYPE (a C/POSIX-ctype database
    -- folds only ASCII). One Go function is the single case-folding
    -- authority for uniqueness, reconcile, and GM-I1 lookups alike.
    group_key           text NOT NULL CHECK (group_key <> ''),
    role_code           tenant_role NOT NULL,
    record_version      bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT chk_gtrm_no_member CHECK (role_code <> 'member'),
    CONSTRAINT group_tenant_role_mappings_record_version_positive
        CHECK (record_version > 0)
);

-- Case-insensitive uniqueness, as on group_dept_role_mappings above.
CREATE UNIQUE INDEX uq_gtrm_tenant_group_key
    ON group_tenant_role_mappings (tenant_id, group_key);

CREATE TRIGGER trg_touch_gtrm
    BEFORE UPDATE ON group_tenant_role_mappings
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION touch_row();

ALTER TABLE group_tenant_role_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_tenant_role_mappings FORCE ROW LEVEL SECURITY;
REVOKE ALL ON group_tenant_role_mappings FROM PUBLIC;

CREATE POLICY tenant_isolation ON group_tenant_role_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- GDM-1 (LLD §4.2.3): unlike group_dept_role_mappings, a group MAY map to
-- more than one department — the natural key includes department_id.
-- department_id is a cross-*service* reference to the Catalog Service's
-- departments(id), not a local FK (validated at write time via
-- gm:departments, see GM-4/GM-D3).
CREATE TABLE group_dept_mappings (
    id                  uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id           uuid NOT NULL,
    keycloak_group_name text NOT NULL CHECK (keycloak_group_name <> ''),
    -- Case-folded match key, computed by the application
    -- (domain.GroupKey: NFC + Unicode case folding) — never by lower(), whose
    -- result depends on the database's LC_CTYPE (a C/POSIX-ctype database
    -- folds only ASCII). One Go function is the single case-folding
    -- authority for uniqueness, reconcile, and GM-I1 lookups alike.
    group_key           text NOT NULL CHECK (group_key <> ''),
    department_id       uuid NOT NULL,
    record_version      bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT group_dept_mappings_record_version_positive
        CHECK (record_version > 0)
);

-- Case-insensitive uniqueness per (group, department); its leading
-- (tenant_id, group_key) columns also serve GM-I1 lookups and tenant-scoped
-- reads/deletes.
CREATE UNIQUE INDEX uq_gdm_tenant_group_key_dept
    ON group_dept_mappings (tenant_id, group_key, department_id);

CREATE TRIGGER trg_touch_gdm
    BEFORE UPDATE ON group_dept_mappings
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION touch_row();

ALTER TABLE group_dept_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_dept_mappings FORCE ROW LEVEL SECURITY;
REVOKE ALL ON group_dept_mappings FROM PUBLIC;

CREATE POLICY tenant_isolation ON group_dept_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

-- processed_events is the idempotency ledger for the TenantOffboarded
-- consumer. It is not tenant-facing through any API and is not subject to
-- Row-Level Security: event_id is a globally unique identifier minted by
-- the upstream producer, and the only reader/writer is the consumer
-- adapter itself.
--
-- Composite PRIMARY KEY (event_id, consumer) so a second consumer type
-- ever added on this queue in the future dedups independently rather than
-- colliding on a shared event_id-only key. event_id is `uuid`, not `text`:
-- this service's event ids are always genuine UUIDs (validated via
-- uuid.Parse before ever reaching this store — see
-- offboarding_consumer.go). No event_type or expires_at column: retention
-- is enforced by batched-delete pruning against processed_at at cleanup
-- time (8 days, see ProcessedEventsRepository.CleanupExpired), not a
-- precomputed per-row expiry.
CREATE TABLE processed_events (
    event_id     uuid        NOT NULL,
    consumer     text        NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT processed_events_pkey PRIMARY KEY (event_id, consumer)
);

-- Backs the retention cleanup sweep (8-day retention per the LLD).
CREATE INDEX idx_processed_events_processed_at ON processed_events (processed_at);

-- The runtime application role. It must NEVER be granted BYPASSRLS: every
-- statement it issues against the three mapping tables is subject to the
-- FORCE ROW LEVEL SECURITY policies installed above, with no exceptions
-- (not even for the table owner, since ownership alone does not grant a
-- BYPASSRLS bypass once FORCE ROW LEVEL SECURITY is set).
--
-- This migration itself must be run by a role that already has (or is) a
-- superuser / BYPASSRLS role — e.g. the docker-compose "postgres" service
-- superuser, or a dedicated "group_mapping_migrator" role provisioned by
-- infrastructure tooling outside this repository. That is the "migration
-- role" referenced by the LLD; it is provisioned externally, not by this
-- migration, to avoid the chicken-and-egg problem of a migration creating
-- the very role required to run it.
--
-- The role is created NOLOGIN with no password. This migration used to
-- create it LOGIN with a dev password checked into this repository, which
-- on any fresh database left a known credential that — since the role can
-- set app.tenant_id itself — reads and writes every tenant's mappings. The
-- login password is provisioned out of band instead (runbook: "Required
-- before the first release"; docker-compose and the testcontainers fixture
-- do it for local dev): ALTER ROLE group_mapping_app LOGIN PASSWORD '...'.
--
-- A pre-existing role (created by infrastructure) is accepted, but never
-- with SUPERUSER or BYPASSRLS — either would silently void every policy
-- above, so the migration refuses to proceed rather than grant it access.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'group_mapping_app') THEN
        CREATE ROLE group_mapping_app NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'group_mapping_app' AND (rolsuper OR rolbypassrls)) THEN
        RAISE EXCEPTION 'group_mapping_app must be NOSUPERUSER NOBYPASSRLS — row-level security would not apply to it';
    END IF;
END
$$;

-- PUBLIC may not create objects in the public schema (the default only
-- from Postgres 15): the app role needs no DDL at all. This assumes a
-- database dedicated to this service — on a shared Postgres <= 14 database
-- it would also strip other services' PUBLIC CREATE (a no-op on 15+).
-- Run by a migrator that owns neither the schema nor is superuser, it only
-- warns.
REVOKE CREATE ON SCHEMA public FROM PUBLIC;

GRANT USAGE ON SCHEMA public TO group_mapping_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON
    group_dept_role_mappings,
    group_tenant_role_mappings,
    group_dept_mappings,
    processed_events
TO group_mapping_app;
