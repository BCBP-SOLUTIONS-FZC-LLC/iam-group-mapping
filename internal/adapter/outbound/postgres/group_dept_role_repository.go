// Package postgres implements the persistence ports
// (internal/core/port.Group*Repository, IdempotencyStore) against
// PostgreSQL via pgx/v5 and platform-pgcommon's tenant-scoped transaction
// helper. Every statement runs inside a transaction opened by
// withTenantTx (see tenanttx.go), which binds app.tenant_id for that
// transaction only, so Row-Level Security is enforced on every access path
// with no exceptions.
package postgres

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// GroupDeptRoleRepository implements port.GroupDeptRoleRepository against
// group_dept_role_mappings.
type GroupDeptRoleRepository struct {
	pool *pgcommon.Pool
}

var _ port.GroupDeptRoleRepository = (*GroupDeptRoleRepository)(nil)

// NewGroupDeptRoleRepository builds a GroupDeptRoleRepository.
func NewGroupDeptRoleRepository(pool *pgcommon.Pool) *GroupDeptRoleRepository {
	return &GroupDeptRoleRepository{pool: pool}
}

const selectDeptRoleMappingsSQL = `
SELECT id, tenant_id, keycloak_group_name, role_code, record_version, created_at, updated_at
FROM group_dept_role_mappings`

func scanDeptRoleMapping(rows pgx.Rows) (domain.GroupDeptRoleMapping, error) {
	var m domain.GroupDeptRoleMapping
	var roleCode string
	if err := rows.Scan(&m.ID, &m.TenantID, &m.KeycloakGroupName, &roleCode, &m.RecordVersion, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	m.RoleCode = domain.DeptRole(roleCode)
	return m, nil
}

func collectDeptRoleMappings(rows pgx.Rows) ([]domain.GroupDeptRoleMapping, error) {
	result := []domain.GroupDeptRoleMapping{}
	for rows.Next() {
		m, err := scanDeptRoleMapping(rows)
		if err != nil {
			return nil, fmt.Errorf("scan group_dept_role_mappings row: %w", err)
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

// deptRoleKey is the table's natural key (GDRM-1): at most one role per
// group, with no department component on this table at all.
func deptRoleKey(m domain.GroupDeptRoleMapping) string {
	return strings.ToLower(m.KeycloakGroupName)
}

// GetMappings implements GM-1.
func (r *GroupDeptRoleRepository) GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error) {
	var result []domain.GroupDeptRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("query group_dept_role_mappings: %w", err)
		}
		defer rows.Close()
		result, err = collectDeptRoleMappings(rows)
		return err
	})
	return result, err
}

// ResolveGroups implements the direct, cache-bypassing lookup used for
// GM-I1 group resolution.
func (r *GroupDeptRoleRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptRoleMapping, error) {
	lowered := lowerTrim(groupNames)
	var result []domain.GroupDeptRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+`
			WHERE tenant_id = $1 AND lower(keycloak_group_name) = ANY($2)
			ORDER BY keycloak_group_name`, tenantID, lowered)
		if err != nil {
			return fmt.Errorf("query group_dept_role_mappings by group name: %w", err)
		}
		defer rows.Close()
		result, err = collectDeptRoleMappings(rows)
		return err
	})
	return result, err
}

// ReplaceMappings implements GM-2's full-replacement reconcile, atomically
// and idempotently, within a single tenant-scoped transaction.
func (r *GroupDeptRoleRepository) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error) {
	var result []domain.GroupDeptRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		lockRows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+` WHERE tenant_id = $1 FOR UPDATE`, tenantID)
		if err != nil {
			return fmt.Errorf("lock current group_dept_role_mappings: %w", err)
		}
		current, err := collectDeptRoleMappings(lockRows)
		lockRows.Close()
		if err != nil {
			return err
		}

		toInsert, toDelete := domain.Reconcile(current, desired, deptRoleKey)

		if len(toDelete) > 0 {
			// []string + an explicit ::uuid[] cast, not []uuid.UUID: see
			// group_dept_repository.go's ReplaceMappings for why.
			ids := make([]string, len(toDelete))
			for i, m := range toDelete {
				ids[i] = m.ID.String()
			}
			if _, execErr := tx.Exec(ctx, `DELETE FROM group_dept_role_mappings WHERE id = ANY($1::uuid[])`, ids); execErr != nil {
				return fmt.Errorf("delete stale group_dept_role_mappings: %w", execErr)
			}
		}

		// Reconcile keys by keycloak_group_name only (GDRM-1: at most one
		// role per group), so a row "retained" by that key can still carry
		// a different desired role_code — e.g. an admin promoting a group
		// from reviewer to approver without renaming it. Reconcile itself
		// has no notion of this (it only computes insert/delete by key), so
		// it has to be detected here: any desired row whose key matches an
		// existing row's key but whose role_code differs gets an explicit
		// UPDATE. Without this, the LLD's own documented "insert or
		// update" semantics (§5.4 P15-2) silently degrade to "insert or
		// no-op" — the request succeeds with 200 OK but the role_code
		// change is dropped.
		currentByKey := make(map[string]domain.GroupDeptRoleMapping, len(current))
		for _, c := range current {
			currentByKey[deptRoleKey(c)] = c
		}
		for _, m := range desired {
			existing, retained := currentByKey[deptRoleKey(m)]
			if !retained || existing.RoleCode == m.RoleCode {
				continue
			}
			if _, execErr := tx.Exec(ctx, `
				UPDATE group_dept_role_mappings SET role_code = $1::dept_role WHERE id = $2`,
				string(m.RoleCode), existing.ID,
			); execErr != nil {
				return fmt.Errorf("update group_dept_role_mapping %q: %w", m.KeycloakGroupName, execErr)
			}
		}

		for _, m := range toInsert {
			if _, execErr := tx.Exec(ctx, `
				INSERT INTO group_dept_role_mappings (tenant_id, keycloak_group_name, role_code)
				VALUES ($1, $2, $3::dept_role)`,
				tenantID, m.KeycloakGroupName, string(m.RoleCode),
			); execErr != nil {
				return fmt.Errorf("insert group_dept_role_mapping %q: %w", m.KeycloakGroupName, execErr)
			}
		}

		finalRows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("reselect group_dept_role_mappings: %w", err)
		}
		defer finalRows.Close()
		result, err = collectDeptRoleMappings(finalRows)
		return err
	})
	return result, err
}

// DeleteTenantMappings implements the tenant offboarding cascade for
// group_dept_role_mappings.
func (r *GroupDeptRoleRepository) DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var deleted int64
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM group_dept_role_mappings WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("delete group_dept_role_mappings for tenant: %w", err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}

func lowerTrim(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = strings.ToLower(strings.TrimSpace(v))
	}
	return out
}
