package port

import "context"

// CatalogClient is the outbound port to the Catalog Service, used only by
// GM-4 (department mapping) writes to confirm that every referenced
// department exists and is active.
type CatalogClient interface {
	// ValidateDepartments checks each of codes against the Catalog Service
	// (via the department cache when warm) and returns the subset that are
	// missing or inactive. An empty, non-nil slice means every code is
	// valid. err is non-nil only when validation itself could not be
	// performed — the Catalog Service is unreachable and the local cache
	// is cold — in which case callers should surface
	// domain.ErrCatalogUnavailable.
	ValidateDepartments(ctx context.Context, codes []string) ([]string, error)

	// Ping verifies the Catalog Service is reachable, for use by readiness
	// probes.
	Ping(ctx context.Context) error
}
