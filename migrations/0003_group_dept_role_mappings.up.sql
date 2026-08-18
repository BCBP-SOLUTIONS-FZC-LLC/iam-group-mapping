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
-- TestRLS_NoGUCLeakageAcrossPooledConnection.)
CREATE POLICY tenant_isolation ON group_dept_role_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
