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
    role_code           dept_role NOT NULL,
    record_version      bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT uq_group_dept_role_mapping
        UNIQUE (tenant_id, keycloak_group_name),
    CONSTRAINT group_dept_role_mappings_record_version_positive
        CHECK (record_version > 0)
);

-- Case-insensitive keycloak_group_name lookups scoped to a tenant back the
-- JIT resolution path (GM-I1) and the reconcile diff (GM-2).
CREATE INDEX idx_gdrm_tenant ON group_dept_role_mappings (tenant_id);
CREATE INDEX idx_gdrm_tenant_group_lower
    ON group_dept_role_mappings (tenant_id, lower(keycloak_group_name));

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
    role_code           tenant_role NOT NULL,
    record_version      bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT uq_group_tenant_role_mapping
        UNIQUE (tenant_id, keycloak_group_name),
    CONSTRAINT chk_gtrm_no_member CHECK (role_code <> 'member'),
    CONSTRAINT group_tenant_role_mappings_record_version_positive
        CHECK (record_version > 0)
);

CREATE INDEX idx_gtrm_tenant ON group_tenant_role_mappings (tenant_id);
CREATE INDEX idx_gtrm_tenant_group_lower
    ON group_tenant_role_mappings (tenant_id, lower(keycloak_group_name));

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
    department_id       uuid NOT NULL,
    record_version      bigint NOT NULL DEFAULT 1,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT uq_group_dept_mapping
        UNIQUE (tenant_id, keycloak_group_name, department_id),
    CONSTRAINT group_dept_mappings_record_version_positive
        CHECK (record_version > 0)
);

CREATE INDEX idx_gdm_tenant ON group_dept_mappings (tenant_id);
CREATE INDEX idx_gdm_tenant_group_lower
    ON group_dept_mappings (tenant_id, lower(keycloak_group_name));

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
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'group_mapping_app') THEN
        -- Dev-only password, matching the credential wired through
        -- docker-compose.yml for local development. Production
        -- deployments must rotate this out of band (e.g. ALTER ROLE ...
        -- PASSWORD driven by a secrets manager) — never by editing this
        -- checked-in migration.
        CREATE ROLE group_mapping_app LOGIN PASSWORD 'group_mapping_app_dev_password' NOBYPASSRLS;
    END IF;
END
$$;

GRANT USAGE ON SCHEMA public TO group_mapping_app;

GRANT SELECT, INSERT, UPDATE, DELETE ON
    group_dept_role_mappings,
    group_tenant_role_mappings,
    group_dept_mappings,
    processed_events
TO group_mapping_app;
