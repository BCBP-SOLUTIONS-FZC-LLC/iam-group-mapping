package port

import (
	"context"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// RolesCatalogClient is the outbound port to the Catalog / Admin Config
// service's roles API (CAT-I3). It is used only by GM-5 (tenant-role mapping)
// writes to confirm that every referenced role_id exists and is assignable.
//
// ADR-0009 (Option C): roles are dynamic — stored in the Catalog roles table,
// not in a fixed Go enum. This client wraps the gm:roles cache-aside layer.
type RolesCatalogClient interface {
	// GetRoles returns the full list of assignable roles for the given tenant:
	// platform defaults (tenant_id IS NULL) plus any custom roles the tenant
	// created. Results are served from the gm:roles cache when warm (600s TTL)
	// and fetched from CAT-I3 on a miss.
	//
	// err is non-nil only when neither the cache nor the Catalog Service could
	// be reached; callers should surface domain.ErrCatalogUnavailable.
	GetRoles(ctx context.Context, tenantID uuid.UUID) ([]domain.CatalogRole, error)

	// ValidateRoles checks each of roleIDs against the roles list for tenantID
	// and returns two slices:
	//   - invalid: role IDs that do not exist or are inactive.
	//   - nonAssignable: role IDs that exist but cannot be assigned (e.g. member).
	// An empty non-nil invalid slice means every id is valid and assignable.
	// err is non-nil only when validation itself could not be performed.
	ValidateRoles(ctx context.Context, tenantID uuid.UUID, roleIDs []uuid.UUID) (invalid []uuid.UUID, nonAssignable []uuid.UUID, err error)

	// RoleNameByID returns the role_name string for the given role_id from the
	// gm:roles cache. Used to enrich GroupTenantRoleMapping.RoleName for the
	// owner-guard check and the GM-I1 response.
	RoleNameByID(ctx context.Context, tenantID uuid.UUID, roleID uuid.UUID) (string, error)
}
