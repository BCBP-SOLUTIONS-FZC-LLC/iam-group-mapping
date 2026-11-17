-- Reverts 0002_audit_outbox's policies and grants. pending_audit_entries
-- itself belongs to platform-audit (platform_audit_schema_migrations) and is
-- not dropped here. group_mapping_audit_drainer is deliberately not dropped
-- (roles are cluster-wide; see 0001_init.down.sql).

DROP POLICY IF EXISTS audit_drainer_all ON public.pending_audit_entries;
DROP POLICY IF EXISTS tenant_isolation ON public.pending_audit_entries;

REVOKE ALL PRIVILEGES ON public.pending_audit_entries FROM group_mapping_audit_drainer;
REVOKE ALL PRIVILEGES ON public.pending_audit_entries FROM group_mapping_app;
REVOKE USAGE ON SCHEMA public FROM group_mapping_audit_drainer;

-- Row security deliberately stays ENABLE + FORCE: the table (and every
-- tenant's pending rows) survives the down, and with no permissive policy
-- left any later grant still sees zero rows instead of all of them.
