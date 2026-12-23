-- Migration 0003: Dynamic tenant-level roles (ADR-0009 Option C)
--
-- Context
-- -------
-- The fixed `tenant_role` Postgres enum (tenant_owner, tenant_admin,
-- tender_admin, member) is replaced by a `role_id uuid` column that
-- references the Catalog / Admin Config service's roles table at the
-- application layer. This enables Director, Managing Director and any
-- future company-defined roles without schema changes or redeployment.
--
-- Deployment sequence
-- -------------------
-- This migration must run BEFORE the new binary is deployed:
--   1. Apply this migration (adds role_id column, index, NOT NULL after backfill).
--   2. Deploy the new binary (reads and writes role_id; never writes role_code).
--   3. Backfill role_id from Catalog for any rows still NULL (see below).
--   4. After full backfill: apply the separate cleanup migration
--      0004_drop_tenant_role_enum.up.sql (drops role_code column and enum).
--
-- VerifyRuntime (startup_check.go) rejects a binary that boots against a
-- database where group_tenant_role_mappings has no role_id column, so
-- running migrations before deploy is a hard gate, not a suggestion.
--
-- Application role
-- ----------------
-- The existing GRANT on group_tenant_role_mappings (SELECT, INSERT, UPDATE,
-- DELETE for group_mapping_app — 0001_init.up.sql line 231) already covers
-- all columns, including role_id. No new GRANT is needed. group_mapping_app
-- must remain NOSUPERUSER NOBYPASSRLS as enforced by 0001_init; this
-- migration adds no new privileges.

-- Step 1: Add role_id column (nullable until backfill completes) and make
-- role_code nullable so the new binary can INSERT rows that only carry role_id.
-- The new binary never writes role_code; existing rows keep their role_code
-- value unchanged. The chk_gtrm_no_member CHECK still passes for new NULLs
-- because NULL <> 'member' evaluates to NULL in SQL, which CHECK treats as
-- satisfied.
ALTER TABLE group_tenant_role_mappings
    ADD COLUMN IF NOT EXISTS role_id uuid;

-- Drop NOT NULL on role_code so INSERTs from the new binary succeed without it.
-- (The column is kept for the backfill window; migration 0004 drops it entirely.)
ALTER TABLE group_tenant_role_mappings
    ALTER COLUMN role_code DROP NOT NULL;

-- Step 2: Index for GM-I1 group-resolution lookups by role_id and for
-- GM-6 reads that filter by role.
-- The leading (tenant_id, role_id) covers:
--   • GM-I1 "give me all groups mapped to this role for tenant X"
--   • Admin queries filtering by role across a tenant's groups
-- group_key already has a unique index (uq_gtrm_tenant_group_key) that
-- covers the reconcile uniqueness constraint; this is an additional
-- non-unique index for role-scoped reads.
CREATE INDEX IF NOT EXISTS idx_gtrm_tenant_role_id
    ON group_tenant_role_mappings (tenant_id, role_id);

-- Step 3: NOT NULL constraint + backfill.
-- After the Catalog seed is applied and all existing role_id values are
-- populated by the application or the backfill script below, enforce NOT
-- NULL. Run these statements manually or in a follow-on migration after
-- confirming zero NULLs:
--
--   -- Verify no NULLs remain:
--   SELECT count(*) FROM group_tenant_role_mappings WHERE role_id IS NULL;
--
--   -- Then enforce:
--   ALTER TABLE group_tenant_role_mappings
--       ALTER COLUMN role_id SET NOT NULL;
--
-- Note: If you need to backfill from the Catalog service's seed data, the
-- authoritative role IDs are available via CAT-I3 GET /api/v1/internal/roles.
-- A typical backfill maps the old role_code text values:
--   UPDATE group_tenant_role_mappings SET role_id = catalog.id
--   FROM (VALUES
--       ('tenant_owner',  '<uuid-from-catalog>'),
--       ('tenant_admin',  '<uuid-from-catalog>'),
--       ('tender_admin',  '<uuid-from-catalog>')
--   ) AS catalog(name, id::uuid)
--   WHERE role_id IS NULL AND role_code::text = catalog.name;
--
-- RLS policies on group_tenant_role_mappings are unchanged: role_id is
-- a plain data column; the USING / WITH CHECK expression still depends
-- only on tenant_id = app.tenant_id GUC.
