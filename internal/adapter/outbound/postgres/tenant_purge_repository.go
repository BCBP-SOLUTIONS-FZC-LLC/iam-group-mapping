package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// TenantPurgeRepository implements port.TenantMappingsPurger: the
// TenantMembershipsPurged cascade over all three mapping tables, in one
// tenant-scoped transaction with its config.group_mapping.purged audit
// entry.
type TenantPurgeRepository struct {
	pool    *pgcommon.Pool
	auditor *Auditor
}

var _ port.TenantMappingsPurger = (*TenantPurgeRepository)(nil)

// NewTenantPurgeRepository builds a TenantPurgeRepository. auditor may be
// nil (no audit entry is recorded).
func NewTenantPurgeRepository(pool *pgcommon.Pool, auditor *Auditor) *TenantPurgeRepository {
	return &TenantPurgeRepository{pool: pool, auditor: auditor}
}

// purgeSQL holds one fixed DELETE per mapping table, in lock order.
var purgeSQL = []struct{ table, sql string }{
	{"group_dept_role_mappings", `DELETE FROM group_dept_role_mappings WHERE tenant_id = $1`},
	{"group_tenant_role_mappings", `DELETE FROM group_tenant_role_mappings WHERE tenant_id = $1`},
	{"group_dept_mappings", `DELETE FROM group_dept_mappings WHERE tenant_id = $1`},
}

// PurgeTenantMappings deletes every row of tenantID from the three mapping
// tables and records the AuditRecord on ctx, with the per-table counts, in
// the same transaction. Each table's reconcile lock is taken first (always
// in the same order; a reconcile holds only one), so a purge never
// interleaves with an in-flight PUT. Idempotent.
func (r *TenantPurgeRepository) PurgeTenantMappings(ctx context.Context, tenantID uuid.UUID) (port.PurgeCounts, error) {
	var counts port.PurgeCounts
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgcommon.Tx) error {
		deleted := make([]int64, len(purgeSQL))
		for i, p := range purgeSQL {
			if err := lockTenantTable(ctx, tx, p.table, tenantID); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, p.sql, tenantID)
			if err != nil {
				return fmt.Errorf("delete %s for tenant: %w", p.table, err)
			}
			deleted[i] = tag.RowsAffected()
		}
		counts = port.PurgeCounts{DeptRole: deleted[0], TenantRole: deleted[1], Dept: deleted[2]}
		return r.auditor.record(ctx, tx, tenantID, map[string]any{
			"dept_role_deleted":   counts.DeptRole,
			"tenant_role_deleted": counts.TenantRole,
			"dept_deleted":        counts.Dept,
		})
	})
	return counts, err
}
