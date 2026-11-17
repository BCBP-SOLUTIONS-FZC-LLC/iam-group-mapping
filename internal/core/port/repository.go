// Package port defines the interfaces (ports, in Ports & Adapters terms)
// that internal/core/service depends on. Inbound adapters (HTTP, consumer)
// depend on the service ports defined here; outbound adapters (postgres,
// valkey, catalogclient) implement the repository/cache/catalog ports.
package port

import (
	"context"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// GroupDeptRoleRepository is the persistence port for
// group_dept_role_mappings.
type GroupDeptRoleRepository interface {
	// GetMappings returns every mapping configured for tenantID, ordered by
	// keycloak_group_name. Never returns nil on success.
	GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error)

	// ReplaceMappings performs a full-replacement reconcile: desired
	// represents the complete target state for tenantID. Rows matching an
	// entry in desired by keycloak_group_name (GDRM-1: at most one role per
	// group, no department component on this table) are retained
	// untouched; rows in desired with no existing match are inserted;
	// existing rows with no match in desired are deleted. The operation is
	// atomic and idempotent — calling it twice with the same desired state
	// produces the same persisted state and no spurious version bumps on
	// the second call. Returns the new full state and a count of what
	// changed (for the write audit log).
	ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, domain.ReconcileSummary, error)

	// ResolveGroups returns the mappings for tenantID whose
	// keycloak_group_name matches one of groupNames (case-insensitive).
	// Used for direct, cache-bypassing resolution.
	ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptRoleMapping, error)

	// DeleteTenantMappings deletes every row scoped to tenantID and returns
	// the number of rows deleted, in a transaction of its own. The
	// offboarding cascade does not use it: it purges all three tables and
	// records its audit entry in one transaction (TenantMappingsPurger).
	DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error)
}

// GroupTenantRoleRepository is the persistence port for
// group_tenant_role_mappings.
type GroupTenantRoleRepository interface {
	GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error)
	// ReplaceMappings is GroupDeptRoleRepository.ReplaceMappings for this
	// table. Each guard runs inside the transaction, under the reconcile
	// lock, against the tenant's current rows; a guard error aborts the
	// write unchanged. GM-5 uses it for domain.CheckOwnerMappingsUnchanged,
	// which must see the locked current state, not a racy earlier read.
	ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping, guards ...func(current []domain.GroupTenantRoleMapping) error) ([]domain.GroupTenantRoleMapping, domain.ReconcileSummary, error)
	ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupTenantRoleMapping, error)
	DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error)
}

// GroupDeptRepository is the persistence port for group_dept_mappings.
type GroupDeptRepository interface {
	GetMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error)
	ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, domain.ReconcileSummary, error)
	ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptMapping, error)
	DeleteTenantMappings(ctx context.Context, tenantID uuid.UUID) (int64, error)
}

// GroupResolver is the persistence port for GM-I1: it resolves group names
// against all three mapping tables in ONE tenant-scoped transaction on one
// pooled connection. Resolving through the three repositories' own
// ResolveGroups instead would hold three connections per login — the
// login-time hot path — and exhaust the pool at a handful of concurrent
// logins.
type GroupResolver interface {
	// ResolveGroups returns every mapping for tenantID whose group name
	// matches one of groupNames by domain.GroupKey. The result's slices are
	// never nil.
	ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error)
}

// PurgeCounts is how many rows a tenant purge deleted from each table.
type PurgeCounts struct {
	DeptRole   int64
	TenantRole int64
	Dept       int64
}

// TenantMappingsPurger is the persistence port for the TenantMembershipsPurged
// cascade: it deletes every row of tenantID from the three mapping tables in
// ONE tenant-scoped transaction, together with the cascade's audit entry
// (the AuditRecord on ctx), so the purge and its audit record commit or
// roll back together. Idempotent: a second call deletes zero rows.
type TenantMappingsPurger interface {
	PurgeTenantMappings(ctx context.Context, tenantID uuid.UUID) (PurgeCounts, error)
}
