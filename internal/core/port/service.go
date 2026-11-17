package port

import (
	"context"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// GroupMappingService is the inbound port implemented by
// internal/core/service and consumed by the HTTP adapter. It covers the
// tenant-admin configuration APIs (GM-1..GM-6) and the internal JIT
// resolution API (GM-I1). Every Replace* takes the authenticated Actor,
// which drives the role-assignment rules (domain.CanManageOwnerMappings)
// and the write audit log.
type GroupMappingService interface {
	GetDeptRoleMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error)
	ReplaceDeptRoleMappings(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error)

	GetDeptMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error)
	ReplaceDeptMappings(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error)

	GetTenantRoleMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error)
	ReplaceTenantRoleMappings(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error)

	ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error)
}

// TenantOffboardingService is the inbound port implemented by
// internal/core/service and consumed by the consumer adapter. It cascades
// the deletion of every mapping owned by a tenant that has been
// offboarded.
type TenantOffboardingService interface {
	// HandleTenantOffboarded deletes all rows scoped to tenantID from the
	// three mapping tables, records one config.group_mapping.purged audit
	// entry for event in the same transaction, and invalidates that
	// tenant's mappings cache entry. It must be idempotent: calling it
	// twice for the same tenant is safe and the second call simply deletes
	// zero rows (and enqueues the same audit key, a no-op or a replay).
	HandleTenantOffboarded(ctx context.Context, tenantID uuid.UUID, event PurgeEvent) error
}
