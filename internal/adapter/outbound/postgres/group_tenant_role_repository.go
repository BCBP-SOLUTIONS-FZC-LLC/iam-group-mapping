package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// GroupTenantRoleRepository implements port.GroupTenantRoleRepository
// against group_tenant_role_mappings.
type GroupTenantRoleRepository struct {
	pool    *pgcommon.Pool
	auditor *Auditor
}

var _ port.GroupTenantRoleRepository = (*GroupTenantRoleRepository)(nil)

// NewGroupTenantRoleRepository builds a GroupTenantRoleRepository.
func NewGroupTenantRoleRepository(pool *pgcommon.Pool) *GroupTenantRoleRepository {
	return &GroupTenantRoleRepository{pool: pool}
}

// WithAuditor makes ReplaceMappings record the write's Audit Log entry (the
// port.AuditRecord on its context) in the reconcile transaction. Without
// it, no entry is recorded.
func (r *GroupTenantRoleRepository) WithAuditor(a *Auditor) *GroupTenantRoleRepository {
	r.auditor = a
	return r
}

const selectTenantRoleMappingsSQL = `
SELECT id, tenant_id, keycloak_group_name, role_code, record_version, created_at, updated_at
FROM group_tenant_role_mappings`

func scanTenantRoleMapping(rows pgcommon.Rows) (domain.GroupTenantRoleMapping, error) {
	var m domain.GroupTenantRoleMapping
	var roleCode string
	if err := rows.Scan(&m.ID, &m.TenantID, &m.KeycloakGroupName, &roleCode, &m.RecordVersion, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return domain.GroupTenantRoleMapping{}, err
	}
	m.RoleCode = domain.TenantRole(roleCode)
	return m, nil
}

func collectTenantRoleMappings(rows pgcommon.Rows) ([]domain.GroupTenantRoleMapping, error) {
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
	return domain.TenantRoleKey(m)
}

// GetMappings implements GM-6.
func (r *GroupTenantRoleRepository) GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error) {
	var result []domain.GroupTenantRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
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
// GM-I1 group resolution, matching on group_key (domain.GroupKey) — see
// GroupResolutionRepository for the single-transaction form GM-I1 uses.
func (r *GroupTenantRoleRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupTenantRoleMapping, error) {
	var result []domain.GroupTenantRoleMapping
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		var err error
		result, err = resolveTenantRoleMappings(ctx, tx, tenantID, groupKeys(groupNames))
		return err
	})
	return result, err
}

func resolveTenantRoleMappings(ctx context.Context, tx pgcommon.Tx, tenantID uuid.UUID, keys []string) ([]domain.GroupTenantRoleMapping, error) {
	rows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+`
		WHERE tenant_id = $1 AND group_key = ANY($2::text[])
		ORDER BY keycloak_group_name`, tenantID, keys)
	if err != nil {
		return nil, fmt.Errorf("query group_tenant_role_mappings by group name: %w", err)
	}
	defer rows.Close()
	return collectTenantRoleMappings(rows)
}

// ReplaceMappings implements GM-5's full-replacement reconcile, atomically
// and idempotently, within a single tenant-scoped transaction. Rejection
// of role_code == "member" is enforced by the service layer before this
// method is ever called.
func (r *GroupTenantRoleRepository) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping, guards ...func(current []domain.GroupTenantRoleMapping) error) ([]domain.GroupTenantRoleMapping, domain.ReconcileSummary, error) {
	var result []domain.GroupTenantRoleMapping
	var summary domain.ReconcileSummary
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		summary = domain.ReconcileSummary{}
		if err := lockTenantTable(ctx, tx, "group_tenant_role_mappings", tenantID); err != nil {
			return err
		}
		currentRows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY created_at, id`, tenantID)
		if err != nil {
			return fmt.Errorf("read current group_tenant_role_mappings: %w", err)
		}
		current, err := collectTenantRoleMappings(currentRows)
		currentRows.Close()
		if err != nil {
			return err
		}
		current = preferRequestedSpelling(current, desired, func(m domain.GroupTenantRoleMapping) string { return m.KeycloakGroupName })

		for _, guard := range guards {
			if guardErr := guard(current); guardErr != nil {
				return guardErr
			}
		}

		toInsert, toDelete := domain.Reconcile(current, desired, tenantRoleKey)
		summary.Inserted, summary.Deleted = len(toInsert), len(toDelete)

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

		// Reconcile keys by keycloak_group_name only (GTRM-1: at most one
		// role per group), so a row "retained" by that key can still carry
		// a different desired role_code — e.g. an admin promoting a group
		// from member-adjacent to owner-tier without renaming it. Reconcile
		// itself has no notion of this (it only computes insert/delete by
		// key), so it has to be detected here: any desired row whose key
		// matches an existing row's key but whose role_code differs gets
		// an explicit UPDATE. Without this, the LLD's own documented
		// "insert or update" semantics (§5.4 P29-1..3) silently degrade to
		// "insert or no-op" — the request succeeds with 200 OK but the
		// role_code change is dropped.
		stored, err := storedGroupKeys(ctx, tx, "group_tenant_role_mappings", tenantID)
		if err != nil {
			return err
		}
		currentByKey := make(map[string]domain.GroupTenantRoleMapping, len(current))
		for _, c := range current {
			// Keep the first row per key, as domain.Reconcile does (it deletes
			// the rest).
			if _, dup := currentByKey[tenantRoleKey(c)]; !dup {
				currentByKey[tenantRoleKey(c)] = c
			}
		}
		// One statement each for updates and inserts, over unnest()ed
		// arrays — see GroupDeptRoleRepository.ReplaceMappings.
		var updIDs, updNames, updKeys, updRoles []string
		for _, m := range desired {
			key := tenantRoleKey(m)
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
				UPDATE group_tenant_role_mappings AS m
				SET role_code = u.role_code::tenant_role, keycloak_group_name = u.name, group_key = u.key
				FROM unnest($1::uuid[], $2::text[], $3::text[], $4::text[]) AS u(id, name, key, role_code)
				WHERE m.id = u.id`,
				updIDs, updNames, updKeys, updRoles,
			)
			if execErr != nil {
				return fmt.Errorf("update group_tenant_role_mappings: %w", execErr)
			}
			summary.Updated = int(tag.RowsAffected())
		}

		if len(toInsert) > 0 {
			names, keys, roles := make([]string, len(toInsert)), make([]string, len(toInsert)), make([]string, len(toInsert))
			for i, m := range toInsert {
				names[i], keys[i], roles[i] = m.KeycloakGroupName, tenantRoleKey(m), string(m.RoleCode)
			}
			if _, execErr := tx.Exec(ctx, `
				INSERT INTO group_tenant_role_mappings (tenant_id, keycloak_group_name, group_key, role_code)
				SELECT $1, name, key, role_code::tenant_role
				FROM unnest($2::text[], $3::text[], $4::text[]) AS t(name, key, role_code)`,
				tenantID, names, keys, roles,
			); execErr != nil {
				return fmt.Errorf("insert group_tenant_role_mappings: %w", execErr)
			}
		}

		// The audit entry goes in after the diff is applied and before the
		// reselect, on the same transaction: it commits iff the write does.
		if auditErr := r.auditor.record(ctx, tx, tenantID, nil); auditErr != nil {
			return auditErr
		}

		finalRows, err := tx.Query(ctx, selectTenantRoleMappingsSQL+` WHERE tenant_id = $1 ORDER BY keycloak_group_name`, tenantID)
		if err != nil {
			return fmt.Errorf("reselect group_tenant_role_mappings: %w", err)
		}
		defer finalRows.Close()
		result, err = collectTenantRoleMappings(finalRows)
		return err
	})
	return result, summary, err
}

// DeleteTenantMappings deletes every group_tenant_role_mappings row of a tenant. The
// offboarding cascade uses TenantPurgeRepository instead (one transaction
// for all three tables and its audit entry).
func (r *GroupTenantRoleRepository) DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var deleted int64
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		if err := lockTenantTable(ctx, tx, "group_tenant_role_mappings", tenantID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM group_tenant_role_mappings WHERE tenant_id = $1`, tenantID)
		if err != nil {
			return fmt.Errorf("delete group_tenant_role_mappings for tenant: %w", err)
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}
