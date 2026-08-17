package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// GroupTenantRoleRepository implements port.GroupTenantRoleRepository
// against group_tenant_role_mappings.
type GroupTenantRoleRepository struct {
	pool *pgcommon.Pool
}

var _ port.GroupTenantRoleRepository = (*GroupTenantRoleRepository)(nil)

// NewGroupTenantRoleRepository builds a GroupTenantRoleRepository.
func NewGroupTenantRoleRepository(pool *pgcommon.Pool) *GroupTenantRoleRepository {
	return &GroupTenantRoleRepository{pool: pool}
}

const selectTenantRoleMappingsSQL = `
SELECT id, tenant_id, keycloak_group_name, role_code, record_version, created_at, updated_at
FROM group_tenant_role_mappings`

func scanTenantRoleMapping(rows pgx.Rows) (domain.GroupTenantRoleMapping, error) {
	var m domain.GroupTenantRoleMapping
	var roleCode string
	if err := rows.Scan(&m.ID, &m.TenantID, &m.KeycloakGroupName, &roleCode, &m.RecordVersion, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return domain.GroupTenantRoleMapping{}, err
	}
	m.RoleCode = domain.TenantRole(roleCode)
	return m, nil
}

func collectTenantRoleMappings(rows pgx.Rows) ([]domain.GroupTenantRoleMapping, error) {
	result := []domain.GroupTenantRoleMapping{}
	for rows.Next() {
		m, err := scanTenantRoleMapping(rows)
		if err != nil {
			return nil, fmt.Errorf("scan group_tenant_role_mappings row: %w", err)
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

// tenantRoleKey is the table's natural key (GTRM-1): at most one role per
// group, identically to GDRM-1.
func tenantRoleKey(m domain.GroupTenantRoleMapping) string {
	return strings.ToLower(m.KeycloakGroupName)
}

// GetMappings implements GM-6.
func (r *GroupTenantRoleRepository) GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error) {
	var result []domain.GroupTenantRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("query group_tenant_role_mappings: %w", err)
		}
		defer rows.Close()
		result, err = collectTenantRoleMappings(rows)
		return err
	})
	return result, err
}

// ResolveGroups implements the direct, cache-bypassing lookup used for
// GM-I1 group resolution.
func (r *GroupTenantRoleRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupTenantRoleMapping, error) {
	lowered := lowerTrim(groupNames)
	var result []domain.GroupTenantRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+`
			WHERE tenant_id = $1 AND lower(keycloak_group_name) = ANY($2)
			ORDER BY keycloak_group_name`, tenantID, lowered)
		if err != nil {
			return fmt.Errorf("query group_tenant_role_mappings by group name: %w", err)
		}
		defer rows.Close()
		result, err = collectTenantRoleMappings(rows)
		return err
	})
	return result, err
}

// ReplaceMappings implements GM-5's full-replacement reconcile, atomically
// and idempotently, within a single tenant-scoped transaction. Rejection
// of role_code == "member" is enforced by the service layer before this
// method is ever called.
func (r *GroupTenantRoleRepository) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error) {
	var result []domain.GroupTenantRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		lockRows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+` WHERE tenant_id = $1 FOR UPDATE`, tenantID)
		if err != nil {
			return fmt.Errorf("lock current group_tenant_role_mappings: %w", err)
		}
		current, err := collectTenantRoleMappings(lockRows)
		lockRows.Close()
		if err != nil {
			return err
		}

		toInsert, toDelete := domain.Reconcile(current, desired, tenantRoleKey)

		if len(toDelete) > 0 {
			// []string + an explicit ::uuid[] cast, not []uuid.UUID: see
			// group_dept_repository.go's ReplaceMappings for why.
			ids := make([]string, len(toDelete))
			for i, m := range toDelete {
				ids[i] = m.ID.String()
			}
			if _, execErr := tx.Exec(ctx, `DELETE FROM group_tenant_role_mappings WHERE id = ANY($1::uuid[])`, ids); execErr != nil {
				return fmt.Errorf("delete stale group_tenant_role_mappings: %w", execErr)
			}
		}

		for _, m := range toInsert {
			if _, execErr := tx.Exec(ctx, `
				INSERT INTO group_tenant_role_mappings (tenant_id, keycloak_group_name, role_code)
				VALUES ($1, $2, $3::tenant_role)`,
				tenantID, m.KeycloakGroupName, string(m.RoleCode),
			); execErr != nil {
				return fmt.Errorf("insert group_tenant_role_mapping %q: %w", m.KeycloakGroupName, execErr)
			}
		}

		finalRows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("reselect group_tenant_role_mappings: %w", err)
		}
		defer finalRows.Close()
		result, err = collectTenantRoleMappings(finalRows)
		return err
	})
	return result, err
}

// DeleteTenantMappings implements the tenant offboarding cascade for
// group_tenant_role_mappings.
func (r *GroupTenantRoleRepository) DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var deleted int64
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM group_tenant_role_mappings WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("delete group_tenant_role_mappings for tenant: %w", err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}
