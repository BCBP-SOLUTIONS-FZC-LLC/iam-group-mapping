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

-- See migrations/0003_group_dept_role_mappings.up.sql for why NULLIF(...,'')
-- is required before the ::uuid cast to stay fail-closed under connection
-- reuse (e.g. PgBouncer transaction pooling).
CREATE POLICY tenant_isolation ON group_tenant_role_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
