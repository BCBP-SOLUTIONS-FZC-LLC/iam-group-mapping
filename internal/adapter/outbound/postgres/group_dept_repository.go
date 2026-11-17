package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// GroupDeptRepository implements port.GroupDeptRepository against
// group_dept_mappings.
type GroupDeptRepository struct {
	pool    *pgcommon.Pool
	auditor *Auditor
}

var _ port.GroupDeptRepository = (*GroupDeptRepository)(nil)

// NewGroupDeptRepository builds a GroupDeptRepository.
func NewGroupDeptRepository(pool *pgcommon.Pool) *GroupDeptRepository {
	return &GroupDeptRepository{pool: pool}
}

// WithAuditor makes ReplaceMappings record the write's Audit Log entry (the
// port.AuditRecord on its context) in the reconcile transaction. Without
// it, no entry is recorded.
func (r *GroupDeptRepository) WithAuditor(a *Auditor) *GroupDeptRepository {
	r.auditor = a
	return r
}

const selectDeptMappingsSQL = `
SELECT id, tenant_id, keycloak_group_name, department_id, record_version, created_at, updated_at
FROM group_dept_mappings`

func scanDeptMapping(rows pgcommon.Rows) (domain.GroupDeptMapping, error) {
	var m domain.GroupDeptMapping
	if err := rows.Scan(&m.ID, &m.TenantID, &m.KeycloakGroupName, &m.DepartmentID, &m.RecordVersion, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return domain.GroupDeptMapping{}, err
	}
	return m, nil
}

func collectDeptMappings(rows pgcommon.Rows) ([]domain.GroupDeptMapping, error) {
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
	return domain.DeptKey(m)
}

// GetMappings implements GM-3.
func (r *GroupDeptRepository) GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error) {
	var result []domain.GroupDeptMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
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
// GM-I1 group resolution, matching on group_key (domain.GroupKey) — see
// GroupResolutionRepository for the single-transaction form GM-I1 uses.
func (r *GroupDeptRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptMapping, error) {
	var result []domain.GroupDeptMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		var err error
		result, err = resolveDeptMappings(ctx, tx, tenantID, groupKeys(groupNames))
		return err
	})
	return result, err
}

func resolveDeptMappings(ctx context.Context, tx pgcommon.Tx, tenantID uuid.UUID, keys []string) ([]domain.GroupDeptMapping, error) {
	rows, err := tx.Query(ctx, selectDeptMappingsSQL+`
		WHERE tenant_id = $1 AND group_key = ANY($2::text[])
		ORDER BY keycloak_group_name`, tenantID, keys)
	if err != nil {
		return nil, fmt.Errorf("query group_dept_mappings by group name: %w", err)
	}
	defer rows.Close()
	return collectDeptMappings(rows)
}

// ReplaceMappings implements GM-4's full-replacement reconcile, atomically
// and idempotently, within a single tenant-scoped transaction. Catalog
// validation of every referenced department has already been performed by
// the service layer before this method is ever called.
func (r *GroupDeptRepository) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, domain.ReconcileSummary, error) {
	var result []domain.GroupDeptMapping
	var summary domain.ReconcileSummary
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		summary = domain.ReconcileSummary{}
		if err := lockTenantTable(ctx, tx, "group_dept_mappings", tenantID); err != nil {
			return err
		}
		currentRows, err := tx.Query(ctx, selectDeptMappingsSQL+` WHERE tenant_id = $1 ORDER BY created_at, id`, tenantID)
		if err != nil {
			return fmt.Errorf("read current group_dept_mappings: %w", err)
		}
		current, err := collectDeptMappings(currentRows)
		currentRows.Close()
		if err != nil {
			return err
		}
		current = preferRequestedSpelling(current, desired, func(m domain.GroupDeptMapping) string { return m.KeycloakGroupName })

		toInsert, toDelete := domain.Reconcile(current, desired, deptKey)
		summary.Inserted, summary.Deleted = len(toInsert), len(toDelete)

		if len(toDelete) > 0 {
			// []string + an explicit ::uuid[] cast, not []uuid.UUID: under
			// PGBouncerMode's SimpleProtocol query exec mode (see
			// cmd/group-mapping/main.go), pgx has no Describe round-trip to
			// discover the uuid[] element OID and fails to encode a raw
			// []uuid.UUID slice ("cannot find encode plan"). A []string
			// array-encodes as text[] natively; Postgres casts it itself.
			ids := make([]string, len(toDelete))
			for i, m := range toDelete {
				ids[i] = m.ID.String()
			}
			if _, execErr := tx.Exec(ctx, `DELETE FROM group_dept_mappings WHERE id = ANY($1::uuid[])`, ids); execErr != nil {
				return fmt.Errorf("delete stale group_dept_mappings: %w", execErr)
			}
		}

		// Retained rows whose group-name spelling changed (the key is
		// case-insensitive) get the new spelling, so a case-only rename is
		// not a silent no-op.
		stored, err := storedGroupKeys(ctx, tx, "group_dept_mappings", tenantID)
		if err != nil {
			return err
		}
		currentByKey := make(map[string]domain.GroupDeptMapping, len(current))
		for _, c := range current {
			// Keep the first row per key, as domain.Reconcile does (it deletes
			// the rest).
			if _, dup := currentByKey[deptKey(c)]; !dup {
				currentByKey[deptKey(c)] = c
			}
		}
		// One statement each for renames and inserts, over unnest()ed
		// arrays — see GroupDeptRoleRepository.ReplaceMappings.
		var updIDs, updNames, updKeys []string
		for _, m := range desired {
			existing, retained := currentByKey[deptKey(m)]
			groupKey := domain.GroupKey(m.KeycloakGroupName)
			// Also rewritten when the stored group_key is stale (see
			// storedGroupKeys).
			if !retained || (existing.KeycloakGroupName == m.KeycloakGroupName && stored[existing.ID] == groupKey) {
				continue
			}
			updIDs = append(updIDs, existing.ID.String())
			updNames = append(updNames, m.KeycloakGroupName)
			updKeys = append(updKeys, groupKey)
		}
		if len(updIDs) > 0 {
			tag, execErr := tx.Exec(ctx, `
				UPDATE group_dept_mappings AS m SET keycloak_group_name = u.name, group_key = u.key
				FROM unnest($1::uuid[], $2::text[], $3::text[]) AS u(id, name, key)
				WHERE m.id = u.id`,
				updIDs, updNames, updKeys,
			)
			if execErr != nil {
				return fmt.Errorf("rename group_dept_mappings: %w", execErr)
			}
			summary.Updated = int(tag.RowsAffected())
		}

		if len(toInsert) > 0 {
			names, keys, depts := make([]string, len(toInsert)), make([]string, len(toInsert)), make([]string, len(toInsert))
			for i, m := range toInsert {
				names[i], keys[i], depts[i] = m.KeycloakGroupName, domain.GroupKey(m.KeycloakGroupName), m.DepartmentID.String()
			}
			if _, execErr := tx.Exec(ctx, `
				INSERT INTO group_dept_mappings (tenant_id, keycloak_group_name, group_key, department_id)
				SELECT $1, name, key, department_id
				FROM unnest($2::text[], $3::text[], $4::uuid[]) AS t(name, key, department_id)`,
				tenantID, names, keys, depts,
			); execErr != nil {
				return fmt.Errorf("insert group_dept_mappings: %w", execErr)
			}
		}

		// The audit entry goes in after the diff is applied and before the
		// reselect, on the same transaction: it commits iff the write does.
		if auditErr := r.auditor.record(ctx, tx, tenantID, nil); auditErr != nil {
			return auditErr
		}

		finalRows, err := tx.Query(ctx, selectDeptMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("reselect group_dept_mappings: %w", err)
		}
		defer finalRows.Close()
		result, err = collectDeptMappings(finalRows)
		return err
	})
	return result, summary, err
}

// DeleteTenantMappings deletes every group_dept_mappings row of a tenant. The
// offboarding cascade uses TenantPurgeRepository instead (one transaction
// for all three tables and its audit entry).
func (r *GroupDeptRepository) DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var deleted int64
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		if err := lockTenantTable(ctx, tx, "group_dept_mappings", tenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM group_dept_mappings WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("delete group_dept_mappings for tenant: %w", err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}
