CREATE TABLE group_tenant_role_mappings (
    id             uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid NOT NULL,
    group_name     text NOT NULL,
    tenant_role    tenant_role NOT NULL,
    record_version integer NOT NULL DEFAULT 1,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT group_tenant_role_mappings_natural_key
        UNIQUE (tenant_id, group_name, tenant_role)
);

CREATE INDEX idx_group_tenant_role_mappings_tenant_group_lower
    ON group_tenant_role_mappings (tenant_id, lower(group_name));

CREATE TRIGGER trg_group_tenant_role_mappings_touch
    BEFORE UPDATE ON group_tenant_role_mappings
    FOR EACH ROW
    WHEN (OLD.* IS DISTINCT FROM NEW.*)
    EXECUTE FUNCTION touch_row();

ALTER TABLE group_tenant_role_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_tenant_role_mappings FORCE ROW LEVEL SECURITY;

-- See migrations/0003_group_dept_role_mappings.up.sql for why NULLIF(...,'')
-- is required before the ::uuid cast to stay fail-closed under connection
-- reuse (e.g. PgBouncer transaction pooling).
CREATE POLICY tenant_isolation_group_tenant_role_mappings ON group_tenant_role_mappings
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
