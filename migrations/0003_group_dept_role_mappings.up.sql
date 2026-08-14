CREATE TABLE group_dept_role_mappings (
    id             uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid NOT NULL,
    group_name     text NOT NULL,
    department     text NOT NULL,
    dept_role      dept_role NOT NULL,
    record_version integer NOT NULL DEFAULT 1,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT group_dept_role_mappings_natural_key
        UNIQUE (tenant_id, group_name, department, dept_role)
);

-- Case-insensitive group_name lookups scoped to a tenant back the JIT
-- resolution path (GM-I1) and the reconcile diff (GM-2).
CREATE INDEX idx_group_dept_role_mappings_tenant_group_lower
    ON group_dept_role_mappings (tenant_id, lower(group_name));

CREATE TRIGGER trg_group_dept_role_mappings_touch
    BEFORE UPDATE ON group_dept_role_mappings
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION touch_row();

ALTER TABLE group_dept_role_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_dept_role_mappings FORCE ROW LEVEL SECURITY;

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
-- type uuid" error on the bare '' value.
CREATE POLICY tenant_isolation_group_dept_role_mappings ON group_dept_role_mappings
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
