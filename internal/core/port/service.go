package port

import (
	"context"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
)

// GroupMappingService is the inbound port implemented by
// internal/core/service and consumed by the HTTP adapter. It covers the
// tenant-admin configuration APIs (GM-1..GM-6) and the internal JIT
// resolution API (GM-I1).
type GroupMappingService interface {
	GetDeptRoleMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error)
	ReplaceDeptRoleMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error)

	GetDeptMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error)
	ReplaceDeptMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error)

	GetTenantRoleMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error)
	ReplaceTenantRoleMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error)

	ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error)
}

// TenantOffboardingService is the inbound port implemented by
// internal/core/service and consumed by the consumer adapter. It cascades
// the deletion of every mapping owned by a tenant that has been
// offboarded.
type TenantOffboardingService interface {
	// HandleTenantOffboarded deletes all rows scoped to tenantID from the
	// three mapping tables and invalidates that tenant's mappings cache
	// entry. It must be idempotent: calling it twice for the same tenant
	// is safe and the second call simply deletes zero rows.
	HandleTenantOffboarded(ctx context.Context, tenantID uuid.UUID) error
}
