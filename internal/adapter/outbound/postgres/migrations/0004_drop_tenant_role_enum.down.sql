-- Rollback 0004: Restore role_code column and tenant_role enum.
-- Development only — data cannot be restored, only structure.

-- Step 1: Recreate tenant_role enum.
CREATE TYPE tenant_role AS ENUM (
    'tenant_owner',
    'tenant_admin',
    'tender_admin',
    'member'
);

-- Step 2: Re-add role_code column (nullable — original values are lost).
ALTER TABLE group_tenant_role_mappings
    ADD COLUMN IF NOT EXISTS role_code tenant_role;

-- Step 3: Restore CHECK constraint.
ALTER TABLE group_tenant_role_mappings
    ADD CONSTRAINT chk_gtrm_no_member CHECK (role_code <> 'member');

-- Step 4: Remove NOT NULL from role_id (restores 0003 state).
ALTER TABLE group_tenant_role_mappings
    ALTER COLUMN role_id DROP NOT NULL;
