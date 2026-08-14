-- The runtime application role. It must NEVER be granted BYPASSRLS: every
-- statement it issues against the three mapping tables is subject to the
-- FORCE ROW LEVEL SECURITY policies installed in prior migrations, with no
-- exceptions (not even for the table owner, since ownership alone does not
-- grant a BYPASSRLS bypass once FORCE ROW LEVEL SECURITY is set).
--
-- This migration itself must be run by a role that already has (or is) a
-- superuser / BYPASSRLS role — e.g. the docker-compose "postgres" service
-- superuser, or a dedicated "group_mapping_migrator" role provisioned by
-- infrastructure tooling outside this repository. That is the "migration
-- role" referenced by the LLD; it is provisioned externally, not by this
-- migration set, to avoid the chicken-and-egg problem of a migration
-- creating the very role required to run it.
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
