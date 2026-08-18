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

-- See migrations/0003_group_dept_role_mappings.up.sql for why NULLIF(...,'')
-- is required before the ::uuid cast to stay fail-closed under connection
-- reuse (e.g. PgBouncer transaction pooling).
CREATE POLICY tenant_isolation ON group_dept_mappings
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
