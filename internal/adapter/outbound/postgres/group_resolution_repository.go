package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// GroupResolutionRepository implements port.GroupResolver: GM-I1's three
// per-table lookups run as three statements inside one withTenantTx, so a
// login holds one pooled connection for one transaction instead of three.
type GroupResolutionRepository struct {
	pool *pgcommon.Pool
}

var _ port.GroupResolver = (*GroupResolutionRepository)(nil)

// NewGroupResolutionRepository builds a GroupResolutionRepository.
func NewGroupResolutionRepository(pool *pgcommon.Pool) *GroupResolutionRepository {
	return &GroupResolutionRepository{pool: pool}
}

// ResolveGroups implements port.GroupResolver.
func (r *GroupResolutionRepository) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error) {
	result := domain.NewGroupResolution()
	keys := groupKeys(groupNames)
	if len(keys) == 0 {
		return result, nil
	}
	err := withTenantTx(ctx, r.pool, tenantID, func(ctx context.Context, tx pgx.Tx) error {
		// Reset on every attempt: withTenantTx may retry the callback.
		result = domain.NewGroupResolution()
		var err error
		if result.DeptRoleMappings, err = resolveDeptRoleMappings(ctx, tx, tenantID, keys); err != nil {
			return err
		}
		if result.TenantRoleMappings, err = resolveTenantRoleMappings(ctx, tx, tenantID, keys); err != nil {
			return err
		}
		result.DeptMappings, err = resolveDeptMappings(ctx, tx, tenantID, keys)
		return err
	})
	if err != nil {
		return domain.GroupResolution{}, err
	}
	return result, nil
}
