-- 0002_audit_outbox — RLS, roles and grants for platform-audit's outbox.
--
-- pending_audit_entries is created and versioned by platform-audit itself
-- (auditoutbox.ApplySchema, tracked in platform_audit_schema_migrations),
-- which postgres.RunMigrations runs BEFORE this service's migrations. This
-- migration adds only what the library leaves to the adopter (platform-audit
-- LLD §4.3, §18.4):
--   • RLS: ENABLE + FORCE, REVOKE ALL FROM PUBLIC, and tenant_isolation on
--     app.tenant_id — the same expression as the mapping tables. GM-2/4/5
--     and the purge cascade enqueue inside withTenantTx, under the write's
--     own tenant GUC. This service writes no platform-wide (…00b1) entries,
--     so WITH CHECK is the plain tenant check.
--   • group_mapping_app: SELECT, INSERT (Enqueue only; the app pool never
--     claims, marks or deletes rows).
--   • group_mapping_audit_drainer: the auditoutbox.Runner's role. NOBYPASSRLS
--     like the app role — no BYPASSRLS credential runs in the pods — and
--     sees every tenant's rows through its own audit_drainer_all policy
--     (§4.3 rule 3). SELECT, INSERT, UPDATE, DELETE: INSERT is needed for
--     the runner's own purge audit entries. It has no grant on any mapping
--     table. Created NOLOGIN; its login password is provisioned out of band,
--     like group_mapping_app's.
--
-- Fails loudly when the table is missing: RLS added later than the table
-- would leave a window with none, so the library schema must come first.

DO $$
BEGIN
    IF to_regclass('public.pending_audit_entries') IS NULL THEN
        RAISE EXCEPTION '0002: pending_audit_entries does not exist — run auditoutbox.ApplySchema (postgres.RunMigrations does) before this service''s migrations';
    END IF;
END
$$;

ALTER TABLE public.pending_audit_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.pending_audit_entries FORCE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS tenant_isolation ON public.pending_audit_entries;
CREATE POLICY tenant_isolation ON public.pending_audit_entries
    FOR ALL
    USING      (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON public.pending_audit_entries FROM PUBLIC;

GRANT SELECT, INSERT ON public.pending_audit_entries TO group_mapping_app;

-- Like group_mapping_app (0001): created NOLOGIN if absent; a pre-existing
-- role is accepted, never with SUPERUSER or BYPASSRLS.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'group_mapping_audit_drainer') THEN
        CREATE ROLE group_mapping_audit_drainer NOLOGIN NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION;
    END IF;
    -- Neither role may inherit the other: the drainer would gain the app's
    -- mapping-table grants (and could bind any tenant's GUC), the app the
    -- drainer's see-every-row outbox policy. Nor may the drainer reach a
    -- SUPERUSER or BYPASSRLS role.
    IF EXISTS (SELECT 1 FROM pg_roles r
               WHERE pg_has_role('group_mapping_audit_drainer', r.oid, 'MEMBER')
                 AND (r.rolsuper OR r.rolbypassrls OR r.rolname = 'group_mapping_app'))
       OR pg_has_role('group_mapping_app', 'group_mapping_audit_drainer', 'MEMBER') THEN
        RAISE EXCEPTION 'group_mapping_audit_drainer must be NOSUPERUSER NOBYPASSRLS and unrelated to group_mapping_app (in either direction)';
    END IF;
END
$$;

GRANT USAGE ON SCHEMA public TO group_mapping_audit_drainer;
GRANT SELECT, INSERT, UPDATE, DELETE ON public.pending_audit_entries TO group_mapping_audit_drainer;

DROP POLICY IF EXISTS audit_drainer_all ON public.pending_audit_entries;
CREATE POLICY audit_drainer_all ON public.pending_audit_entries
    FOR ALL TO group_mapping_audit_drainer
    USING (true) WITH CHECK (true);
