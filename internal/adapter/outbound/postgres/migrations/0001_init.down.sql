REVOKE ALL PRIVILEGES ON
    group_dept_role_mappings,
    group_tenant_role_mappings,
    group_dept_mappings,
    processed_events
FROM group_mapping_app;

REVOKE USAGE ON SCHEMA public FROM group_mapping_app;

DROP ROLE IF EXISTS group_mapping_app;

DROP TABLE IF EXISTS processed_events;
DROP TABLE IF EXISTS group_dept_mappings;
DROP TABLE IF EXISTS group_tenant_role_mappings;
DROP TABLE IF EXISTS group_dept_role_mappings;

DROP FUNCTION IF EXISTS touch_row();

DROP TYPE IF EXISTS tenant_role;
DROP TYPE IF EXISTS dept_role;
