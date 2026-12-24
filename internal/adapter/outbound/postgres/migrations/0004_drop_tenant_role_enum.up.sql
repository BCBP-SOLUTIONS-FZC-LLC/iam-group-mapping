-- Migration 0004: Clean up tenant_role enum and enforce role_id NOT NULL.
--
-- Migration 0003 added role_id (nullable) and made role_code nullable as a
-- safe transition step. This migration completes the cleanup:
--   1. Drops role_code column   — no longer written by the binary
--   2. Drops tenant_role enum   — fixed roles restriction fully removed
--   3. Enforces role_id NOT NULL — data integrity guaranteed
--
-- Pre-condition: table must have zero rows with role_id IS NULL.
-- In development this is always true (fresh DB, seed data uses role_id).

-- Step 1: Drop the CHECK constraint that referenced role_code.
ALTER TABLE group_tenant_role_mappings
    DROP CONSTRAINT IF EXISTS chk_gtrm_no_member;

-- Step 2: Drop role_code — fixed enum column no longer needed.
ALTER TABLE group_tenant_role_mappings
    DROP COLUMN IF EXISTS role_code;

-- Step 3: Enforce NOT NULL on role_id — every mapping must have a valid role.
ALTER TABLE group_tenant_role_mappings
    ALTER COLUMN role_id SET NOT NULL;

-- Step 4: Drop the tenant_role enum type — fixed roles restriction gone.
-- Companies can now use any role from the Catalog (including custom roles).
DROP TYPE IF EXISTS tenant_role;
