REVOKE ALL PRIVILEGES ON
    group_dept_role_mappings,
    group_tenant_role_mappings,
    group_dept_mappings,
    processed_events
FROM group_mapping_app;

REVOKE USAGE ON SCHEMA public FROM group_mapping_app;

DROP ROLE IF EXISTS group_mapping_app;
