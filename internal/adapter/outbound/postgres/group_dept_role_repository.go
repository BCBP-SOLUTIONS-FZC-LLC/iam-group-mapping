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

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// GroupDeptRoleRepository implements port.GroupDeptRoleRepository against
// group_dept_role_mappings.
type GroupDeptRoleRepository struct {
	pool    *pgcommon.Pool
	auditor *Auditor
}

var _ port.GroupDeptRoleRepository = (*GroupDeptRoleRepository)(nil)

// NewGroupDeptRoleRepository builds a GroupDeptRoleRepository.
func NewGroupDeptRoleRepository(pool *pgcommon.Pool) *GroupDeptRoleRepository {
	return &GroupDeptRoleRepository{pool: pool}
}

// WithAuditor makes ReplaceMappings record the write's Audit Log entry (the
// port.AuditRecord on its context) in the reconcile transaction. Without
// it, no entry is recorded.
func (r *GroupDeptRoleRepository) WithAuditor(a *Auditor) *GroupDeptRoleRepository {
	r.auditor = a
	return r
}

const selectDeptRoleMappingsSQL = `
SELECT id, tenant_id, keycloak_group_name, role_code, record_version, created_at, updated_at
FROM group_dept_role_mappings`

func scanDeptRoleMapping(rows pgcommon.Rows) (domain.GroupDeptRoleMapping, error) {
	var m domain.GroupDeptRoleMapping
	var roleCode string
	if err := rows.Scan(&m.ID, &m.TenantID, &m.KeycloakGroupName, &roleCode, &m.RecordVersion, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return domain.GroupDeptRoleMapping{}, err
	}
	m.RoleCode = domain.DeptRole(roleCode)
	return m, nil
}

func collectDeptRoleMappings(rows pgcommon.Rows) ([]domain.GroupDeptRoleMapping, error) {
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
	return domain.DeptRoleKey(m)
}

// GetMappings implements GM-1.
func (r *GroupDeptRoleRepository) GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error) {
	var result []domain.GroupDeptRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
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
// GM-I1 group resolution, matching on group_key (domain.GroupKey) — see
// GroupResolutionRepository for the single-transaction form GM-I1 uses.
func (r *GroupDeptRoleRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptRoleMapping, error) {
	var result []domain.GroupDeptRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		var err error
		result, err = resolveDeptRoleMappings(ctx, tx, tenantID, groupKeys(groupNames))
		return err
	})
	return result, err
}

func resolveDeptRoleMappings(ctx context.Context, tx pgcommon.Tx, tenantID uuid.UUID, keys []string) ([]domain.GroupDeptRoleMapping, error) {
	rows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+`
		WHERE tenant_id = $1 AND group_key = ANY($2::text[])
		ORDER BY keycloak_group_name`, tenantID, keys)
	if err != nil {
		return nil, fmt.Errorf("query group_dept_role_mappings by group name: %w", err)
	}
	defer rows.Close()
	return collectDeptRoleMappings(rows)
}

// ReplaceMappings implements GM-2's full-replacement reconcile, atomically
// and idempotently, within a single tenant-scoped transaction.
func (r *GroupDeptRoleRepository) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, domain.ReconcileSummary, error) {
	var result []domain.GroupDeptRoleMapping
	var summary domain.ReconcileSummary
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		summary = domain.ReconcileSummary{}
		if err := lockTenantTable(ctx, tx, "group_dept_role_mappings", tenantID); err != nil {
			return err
		}
		currentRows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY created_at, id`, tenantID)
		if err != nil {
			return fmt.Errorf("read current group_dept_role_mappings: %w", err)
		}
		current, err := collectDeptRoleMappings(currentRows)
		currentRows.Close()
		if err != nil {
			return err
		}
		current = preferRequestedSpelling(current, desired, func(m domain.GroupDeptRoleMapping) string { return m.KeycloakGroupName })

		toInsert, toDelete := domain.Reconcile(current, desired, deptRoleKey)
		summary.Inserted, summary.Deleted = len(toInsert), len(toDelete)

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
		stored, err := storedGroupKeys(ctx, tx, "group_dept_role_mappings", tenantID)
		if err != nil {
			return err
		}
		currentByKey := make(map[string]domain.GroupDeptRoleMapping, len(current))
		for _, c := range current {
			// Keep the first row per key, as domain.Reconcile does (it deletes
			// the rest).
			if _, dup := currentByKey[deptRoleKey(c)]; !dup {
				currentByKey[deptRoleKey(c)] = c
			}
		}
		// Updates and inserts each go out as ONE statement over unnest()ed
		// arrays rather than one round-trip per row: all of this runs while
		// the tenant's reconcile lock is held, so per-row statements (up to
		// 1,000 for a 500-mapping PUT, each a PgBouncer round-trip) pushed a
		// concurrent writer past its lock_timeout into a spurious 409.
		var updIDs, updNames, updKeys, updRoles []string
		for _, m := range desired {
			key := deptRoleKey(m)
			existing, retained := currentByKey[key]
			// A retained row is also updated when only the spelling of its
			// group name changed (the key is case-insensitive, so "Owners" →
			// "owners" is the same row) — otherwise a case-only rename would
			// return 200 while silently keeping the old spelling — or when
			// its stored group_key is stale (see storedGroupKeys).
			if !retained || (existing.RoleCode == m.RoleCode && existing.KeycloakGroupName == m.KeycloakGroupName && stored[existing.ID] == key) {
				continue
			}
			updIDs = append(updIDs, existing.ID.String())
			updNames = append(updNames, m.KeycloakGroupName)
			updKeys = append(updKeys, key)
			updRoles = append(updRoles, string(m.RoleCode))
		}
		if len(updIDs) > 0 {
			tag, execErr := tx.Exec(ctx, `
				UPDATE group_dept_role_mappings AS m
				SET role_code = u.role_code::dept_role, keycloak_group_name = u.name, group_key = u.key
				FROM unnest($1::uuid[], $2::text[], $3::text[], $4::text[]) AS u(id, name, key, role_code)
				WHERE m.id = u.id`,
				updIDs, updNames, updKeys, updRoles,
			)
			if execErr != nil {
				return fmt.Errorf("update group_dept_role_mappings: %w", execErr)
			}
			summary.Updated = int(tag.RowsAffected())
		}

		if len(toInsert) > 0 {
			names, keys, roles := make([]string, len(toInsert)), make([]string, len(toInsert)), make([]string, len(toInsert))
			for i, m := range toInsert {
				names[i], keys[i], roles[i] = m.KeycloakGroupName, deptRoleKey(m), string(m.RoleCode)
			}
			if _, execErr := tx.Exec(ctx, `
				INSERT INTO group_dept_role_mappings (tenant_id, keycloak_group_name, group_key, role_code)
				SELECT $1, name, key, role_code::dept_role
				FROM unnest($2::text[], $3::text[], $4::text[]) AS t(name, key, role_code)`,
				tenantID, names, keys, roles,
			); execErr != nil {
				return fmt.Errorf("insert group_dept_role_mappings: %w", execErr)
			}
		}

		// The audit entry goes in after the diff is applied and before the
		// reselect, on the same transaction: it commits iff the write does.
		if auditErr := r.auditor.record(ctx, tx, tenantID, nil); auditErr != nil {
			return auditErr
		}

		finalRows, err := tx.Query(ctx, selectDeptRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("reselect group_dept_role_mappings: %w", err)
		}
		defer finalRows.Close()
		result, err = collectDeptRoleMappings(finalRows)
		return err
	})
	return result, summary, err
}

// DeleteTenantMappings deletes every group_dept_role_mappings row of a tenant. The
// offboarding cascade uses TenantPurgeRepository instead (one transaction
// for all three tables and its audit entry).
func (r *GroupDeptRoleRepository) DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var deleted int64
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		if err := lockTenantTable(ctx, tx, "group_dept_role_mappings", tenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM group_dept_role_mappings WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("delete group_dept_role_mappings for tenant: %w", err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}

// groupKeys maps group names to their deduplicated group_key match keys.
func groupKeys(groupNames []string) []string {
	seen := make(map[string]struct{}, len(groupNames))
	keys := make([]string, 0, len(groupNames))
	for _, n := range groupNames {
		k := domain.GroupKey(n)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	return keys
}
