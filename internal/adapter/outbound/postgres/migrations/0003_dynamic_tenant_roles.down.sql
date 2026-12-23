-- Rollback 0003: Remove role_id column and index, restore NOT NULL on role_code.
-- Only safe when the new binary has NOT yet been deployed; a deployed binary
-- always writes role_id and will fail with a missing-column error if this
-- rollback is applied while the binary is running.
DROP INDEX IF EXISTS idx_gtrm_tenant_role_id;
ALTER TABLE group_tenant_role_mappings
    DROP COLUMN IF EXISTS role_id;
ALTER TABLE group_tenant_role_mappings
    ALTER COLUMN role_code SET NOT NULL;
