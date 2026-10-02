REVOKE ALL PRIVILEGES ON
    group_dept_role_mappings,
    group_tenant_role_mappings,
    group_dept_mappings,
    processed_events
FROM group_mapping_app;

REVOKE USAGE ON SCHEMA public FROM group_mapping_app;

-- group_mapping_app is deliberately NOT dropped: roles are cluster-wide,
-- its login password is provisioned out of band, and on a shared cluster it
-- may hold grants in other databases (DROP ROLE would fail there).

-- processed_events belongs to platform-events' inbox schema (inbox_migrations);
-- it is not dropped here.
DROP TABLE IF EXISTS group_dept_mappings;
DROP TABLE IF EXISTS group_tenant_role_mappings;
DROP TABLE IF EXISTS group_dept_role_mappings;

DROP FUNCTION IF EXISTS touch_row();

DROP TYPE IF EXISTS tenant_role;
DROP TYPE IF EXISTS dept_role;
