package port

import (
	"context"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// Cache is the outbound port for the Valkey-backed cache-aside layer.
//
// Two independent cache regions are exposed:
//
//   - Departments: the Catalog Service's department list, keyed
//     "gm:departments" with a 600s TTL. Read only by GM-4 writes to
//     validate department references without a round trip to the Catalog
//     Service on every request.
//   - Mappings: a per-tenant snapshot of every configured mapping (all
//     three tables), keyed "gm:mappings:{tenant}:local" with a 120s TTL.
//     Read by the GM-1/GM-3/GM-6 tenant-admin read endpoints; invalidated
//     on every write (GM-2, GM-4, GM-5) for that tenant. GM-I1's JIT
//     resolution path does NOT use this cache — it is deliberately always
//     a direct read (LLD §6.2, GM-D3): department validity is re-checked
//     only at GM-4 write time, never on a resolution read.
type Cache interface {
	GetDepartments(ctx context.Context) ([]domain.DepartmentValidity, bool, error)
	SetDepartments(ctx context.Context, departments []domain.DepartmentValidity) error

	GetMappings(ctx context.Context, tenantID uuid.UUID) (domain.GroupResolution, bool, error)
	SetMappings(ctx context.Context, tenantID uuid.UUID, snapshot domain.GroupResolution) error
	InvalidateMappings(ctx context.Context, tenantID uuid.UUID) error

	// InvalidateDepartments deletes the gm:departments cache entry so the
	// next GM-4 validation fetches fresh data from the Catalog Service. Called
	// by the catalog consumer on DepartmentCatalogChanged (GM-OMA-12 fix).
	InvalidateDepartments(ctx context.Context) error

	// Ping verifies connectivity, for use by readiness probes.
	Ping(ctx context.Context) error
}
