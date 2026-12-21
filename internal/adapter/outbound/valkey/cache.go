package valkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

const (
	departmentsKey = "gm:departments"
	departmentsTTL = 600 * time.Second

	rolesKeyPrefix = "gm:roles:"
	rolesTTL       = 600 * time.Second

	mappingsKeyPrefix = "gm:mappings:"
	mappingsKeySuffix = ":local"
	mappingsTTL       = 120 * time.Second

	// invalidationFence is what InvalidateMappings writes in place of a
	// plain DEL, for invalidationFenceTTL. SetMappings only writes when the
	// key is absent (SET NX), so a reader that missed the cache, loaded a
	// pre-write snapshot, and only then tries to populate the cache cannot
	// overwrite the fence with that stale snapshot — which a plain DEL
	// would allow, leaving stale admin reads for the full 120s TTL.
	// GetMappings treats the fence as a miss.
	invalidationFence = "__invalidated__"
	// invalidationFenceTTL must outlast the slowest possible reader: one
	// that missed just before the write and loads its snapshot for up to
	// the 15s per-request timeout (three 5s statement_timeout reads). A
	// shorter fence could expire before that reader's SET NX.
	invalidationFenceTTL = 15 * time.Second
)

// Cache implements port.Cache against Valkey.
type Cache struct {
	client *redis.Client
}

var _ port.Cache = (*Cache)(nil)

// NewCache builds a Cache from an already-constructed go-redis client.
func NewCache(client *redis.Client) *Cache {
	return &Cache{client: client}
}

func mappingsKey(tenantID uuid.UUID) string {
	return mappingsKeyPrefix + tenantID.String() + mappingsKeySuffix
}

// mappingsSnapshot is the JSON wire format stored under
// gm:mappings:{tenant}:local. All three fields are always present so a
// partially-populated snapshot is never mistaken for a cache hit with
// missing data.
type mappingsSnapshot struct {
	DeptMappings       []domain.GroupDeptMapping       `json:"dept_mappings"`
	DeptRoleMappings   []domain.GroupDeptRoleMapping   `json:"dept_role_mappings"`
	TenantRoleMappings []domain.GroupTenantRoleMapping `json:"tenant_role_mappings"`
}

// GetDepartments implements the read side of the gm:departments
// Cache-Aside region.
func (c *Cache) GetDepartments(ctx context.Context) ([]domain.DepartmentValidity, bool, error) {
	raw, err := c.client.Get(ctx, departmentsKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("valkey: get %s: %w", departmentsKey, err)
	}

	var departments []domain.DepartmentValidity
	if err := json.Unmarshal(raw, &departments); err != nil {
		return nil, false, fmt.Errorf("valkey: unmarshal %s: %w", departmentsKey, err)
	}
	return departments, true, nil
}

// SetDepartments implements the write side of the gm:departments
// Cache-Aside region, with a 600s TTL.
func (c *Cache) SetDepartments(ctx context.Context, departments []domain.DepartmentValidity) error {
	payload, err := json.Marshal(departments)
	if err != nil {
		return fmt.Errorf("valkey: marshal %s: %w", departmentsKey, err)
	}
	if err := c.client.Set(ctx, departmentsKey, payload, departmentsTTL).Err(); err != nil {
		return fmt.Errorf("valkey: set %s: %w", departmentsKey, err)
	}
	return nil
}

func rolesKey(tenantID uuid.UUID) string { return rolesKeyPrefix + tenantID.String() }

// GetRoles implements the read side of the gm:roles:{tenant} Cache-Aside region.
// ADR-0009: roles are dynamic — cached from CAT-I3 with a 600s TTL.
func (c *Cache) GetRoles(ctx context.Context, tenantID uuid.UUID) ([]domain.CatalogRole, bool, error) {
	key := rolesKey(tenantID)
	raw, err := c.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("valkey: get %s: %w", key, err)
	}
	var roles []domain.CatalogRole
	if err := json.Unmarshal(raw, &roles); err != nil {
		return nil, false, fmt.Errorf("valkey: unmarshal %s: %w", key, err)
	}
	return roles, true, nil
}

// SetRoles populates gm:roles:{tenantID} with the 600s TTL.
func (c *Cache) SetRoles(ctx context.Context, tenantID uuid.UUID, roles []domain.CatalogRole) error {
	key := rolesKey(tenantID)
	payload, err := json.Marshal(roles)
	if err != nil {
		return fmt.Errorf("valkey: marshal %s: %w", key, err)
	}
	if err := c.client.Set(ctx, key, payload, rolesTTL).Err(); err != nil {
		return fmt.Errorf("valkey: set %s: %w", key, err)
	}
	return nil
}

// InvalidateRoles evicts gm:roles:{tenantID}. Called by the roles consumer
// on RoleCatalogChanged events.
func (c *Cache) InvalidateRoles(ctx context.Context, tenantID uuid.UUID) error {
	key := rolesKey(tenantID)
	if err := c.client.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("valkey: invalidate %s: %w", key, err)
	}
	return nil
}

// GetMappings implements the read side of the gm:mappings:{tenant}:local
// Cache-Aside region.
func (c *Cache) GetMappings(ctx context.Context, tenantID uuid.UUID) (domain.GroupResolution, bool, error) {
	key := mappingsKey(tenantID)
	raw, err := c.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return domain.GroupResolution{}, false, nil
	}
	if err != nil {
		return domain.GroupResolution{}, false, fmt.Errorf("valkey: get %s: %w", key, err)
	}
	if string(raw) == invalidationFence {
		return domain.GroupResolution{}, false, nil
	}

	var snap mappingsSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return domain.GroupResolution{}, false, fmt.Errorf("valkey: unmarshal %s: %w", key, err)
	}
	return domain.GroupResolution{
		DeptMappings:       snap.DeptMappings,
		DeptRoleMappings:   snap.DeptRoleMappings,
		TenantRoleMappings: snap.TenantRoleMappings,
	}, true, nil
}

// SetMappings implements the write side of the gm:mappings:{tenant}:local
// Cache-Aside region, with a 120s TTL. It only writes when the key is
// absent (SET NX) — see invalidationFence. Losing that race is not an
// error: the caller already has its snapshot to return.
func (c *Cache) SetMappings(ctx context.Context, tenantID uuid.UUID, snapshot domain.GroupResolution) error {
	key := mappingsKey(tenantID)
	payload, err := json.Marshal(mappingsSnapshot{
		DeptMappings:       snapshot.DeptMappings,
		DeptRoleMappings:   snapshot.DeptRoleMappings,
		TenantRoleMappings: snapshot.TenantRoleMappings,
	})
	if err != nil {
		return fmt.Errorf("valkey: marshal %s: %w", key, err)
	}
	if err := c.client.SetNX(ctx, key, payload, mappingsTTL).Err(); err != nil {
		return fmt.Errorf("valkey: set %s: %w", key, err)
	}
	return nil
}

// InvalidateMappings evicts the gm:mappings:{tenant}:local entry by
// replacing it with a short-lived invalidationFence (see there for why a
// plain DEL is not enough). Called by the service layer after every
// successful GM-2/GM-4/GM-5 write and after the tenant offboarding cascade.
func (c *Cache) InvalidateMappings(ctx context.Context, tenantID uuid.UUID) error {
	key := mappingsKey(tenantID)
	if err := c.client.Set(ctx, key, invalidationFence, invalidationFenceTTL).Err(); err != nil {
		return fmt.Errorf("valkey: invalidate %s: %w", key, err)
	}
	return nil
}

// InvalidateDepartments deletes the gm:departments key so the next
// GM-4 validation call fetches fresh data from the Catalog Service.
// Idempotent: deleting an already-absent key is a no-op.
func (c *Cache) InvalidateDepartments(ctx context.Context) error {
	if err := c.client.Del(ctx, departmentsKey).Err(); err != nil {
		return fmt.Errorf("valkey: invalidate %s: %w", departmentsKey, err)
	}
	return nil
}

// Ping verifies connectivity, for use by readiness probes.
func (c *Cache) Ping(ctx context.Context) error {
	if err := c.client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("valkey: ping: %w", err)
	}
	return nil
}
