package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	pgcommon "github.com/bcbp/platform-pgcommon"
)

// GroupDeptRepository implements port.GroupDeptRepository against
// group_dept_mappings.
type GroupDeptRepository struct {
	pool *pgcommon.Pool
}

var _ port.GroupDeptRepository = (*GroupDeptRepository)(nil)

// NewGroupDeptRepository builds a GroupDeptRepository.
func NewGroupDeptRepository(pool *pgcommon.Pool) *GroupDeptRepository {
	return &GroupDeptRepository{pool: pool}
}

const selectDeptMappingsSQL = `
SELECT id, tenant_id, keycloak_group_name, department_id, record_version, created_at, updated_at
FROM group_dept_mappings`

func scanDeptMapping(rows pgx.Rows) (domain.GroupDeptMapping, error) {
	var m domain.GroupDeptMapping
	if err := rows.Scan(&m.ID, &m.TenantID, &m.KeycloakGroupName, &m.DepartmentID, &m.RecordVersion, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return domain.GroupDeptMapping{}, err
	}
	return m, nil
}

func collectDeptMappings(rows pgx.Rows) ([]domain.GroupDeptMapping, error) {
	result := []domain.GroupDeptMapping{}
	for rows.Next() {
		m, err := scanDeptMapping(rows)
		if err != nil {
			return nil, fmt.Errorf("scan group_dept_mappings row: %w", err)
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

// deptKey is the table's natural key (GDM-1): a group MAY map to more than
// one department, so the department_id is part of the identity, unlike
// GDRM-1/GTRM-1.
func deptKey(m domain.GroupDeptMapping) string {
	return strings.ToLower(m.KeycloakGroupName) + "\x00" + m.DepartmentID.String()
}

// GetMappings implements GM-3.
func (r *GroupDeptRepository) GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error) {
	var result []domain.GroupDeptMapping
	err := pgcommon.WithTenantTx(ctx, r.pool, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectDeptMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("query group_dept_mappings: %w", err)
		}
		defer rows.Close()
		result, err = collectDeptMappings(rows)
		return err
	})
	return result, err
}

// ResolveGroups implements the direct, cache-bypassing lookup used for
// GM-I1 group resolution.
func (r *GroupDeptRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptMapping, error) {
	lowered := lowerTrim(groupNames)
	var result []domain.GroupDeptMapping
	err := pgcommon.WithTenantTx(ctx, r.pool, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectDeptMappingsSQL+`
			WHERE tenant_id = $1 AND lower(keycloak_group_name) = ANY($2)
			ORDER BY keycloak_group_name`, tenantID, lowered)
		if err != nil {
			return fmt.Errorf("query group_dept_mappings by group name: %w", err)
		}
		defer rows.Close()
		result, err = collectDeptMappings(rows)
		return err
	})
	return result, err
}

// ReplaceMappings implements GM-4's full-replacement reconcile, atomically
// and idempotently, within a single tenant-scoped transaction. Catalog
// validation of every referenced department has already been performed by
// the service layer before this method is ever called.
func (r *GroupDeptRepository) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error) {
	var result []domain.GroupDeptMapping
	err := pgcommon.WithTenantTx(ctx, r.pool, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		lockRows, err := tx.Query(ctx, selectDeptMappingsSQL+` WHERE tenant_id = $1 FOR UPDATE`, tenantID)
		if err != nil {
			return fmt.Errorf("lock current group_dept_mappings: %w", err)
		}
		current, err := collectDeptMappings(lockRows)
		lockRows.Close()
		if err != nil {
			return err
		}

		toInsert, toDelete := domain.Reconcile(current, desired, deptKey)

		if len(toDelete) > 0 {
			ids := make([]uuid.UUID, len(toDelete))
			for i, m := range toDelete {
				ids[i] = m.ID
			}
			if _, execErr := tx.Exec(ctx, `DELETE FROM group_dept_mappings WHERE id = ANY($1)`, ids); execErr != nil {
				return fmt.Errorf("delete stale group_dept_mappings: %w", execErr)
			}
		}

		for _, m := range toInsert {
			if _, execErr := tx.Exec(ctx, `
				INSERT INTO group_dept_mappings (tenant_id, keycloak_group_name, department_id)
				VALUES ($1, $2, $3)`,
				tenantID, m.KeycloakGroupName, m.DepartmentID,
			); execErr != nil {
				return fmt.Errorf("insert group_dept_mapping %q/%s: %w", m.KeycloakGroupName, m.DepartmentID, execErr)
			}
		}

		finalRows, err := tx.Query(ctx, selectDeptMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("reselect group_dept_mappings: %w", err)
		}
		defer finalRows.Close()
		result, err = collectDeptMappings(finalRows)
		return err
	})
	return result, err
}

// DeleteTenantMappings implements the tenant offboarding cascade for
// group_dept_mappings.
func (r *GroupDeptRepository) DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var deleted int64
	err := pgcommon.WithTenantTx(ctx, r.pool, tenantID.String(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM group_dept_mappings WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("delete group_dept_mappings for tenant: %w", err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}
