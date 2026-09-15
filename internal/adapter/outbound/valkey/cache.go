package valkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
)

const (
	departmentsKey = "gm:departments"
	departmentsTTL = 600 * time.Second
	// Gap-16: stale-if-error key — 24h so GM-4 stays functional during Catalog outages.
	departmentsStaleKey = "gm:departments:stale"
	departmentsStaleTTL = 24 * time.Hour

	mappingsKeyPrefix = "gm:mappings:"
	mappingsKeySuffix = ":local"
	mappingsTTL       = 120 * time.Second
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

// GetDepartmentsStale implements the stale-if-error read side (Gap-16).
func (c *Cache) GetDepartmentsStale(ctx context.Context) ([]domain.DepartmentValidity, bool, error) {
	raw, err := c.client.Get(ctx, departmentsStaleKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("valkey: get %s: %w", departmentsStaleKey, err)
	}
	var departments []domain.DepartmentValidity
	if err := json.Unmarshal(raw, &departments); err != nil {
		return nil, false, fmt.Errorf("valkey: unmarshal %s: %w", departmentsStaleKey, err)
	}
	return departments, true, nil
}

// SetDepartmentsStale populates the 24h stale-if-error key (Gap-16).
// Called on every successful Catalog fetch alongside SetDepartments.
func (c *Cache) SetDepartmentsStale(ctx context.Context, departments []domain.DepartmentValidity) error {
	payload, err := json.Marshal(departments)
	if err != nil {
		return fmt.Errorf("valkey: marshal %s: %w", departmentsStaleKey, err)
	}
	if err := c.client.Set(ctx, departmentsStaleKey, payload, departmentsStaleTTL).Err(); err != nil {
		return fmt.Errorf("valkey: set %s: %w", departmentsStaleKey, err)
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
// Cache-Aside region, with a 120s TTL.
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
	if err := c.client.Set(ctx, key, payload, mappingsTTL).Err(); err != nil {
		return fmt.Errorf("valkey: set %s: %w", key, err)
	}
	return nil
}

// InvalidateMappings evicts the gm:mappings:{tenant}:local entry. Called by
// the service layer after every successful GM-2/GM-4/GM-5 write and after
// the tenant offboarding cascade.
func (c *Cache) InvalidateMappings(ctx context.Context, tenantID uuid.UUID) error {
	key := mappingsKey(tenantID)
	if err := c.client.Del(ctx, key).Err(); err != nil {
		return fmt.Errorf("valkey: del %s: %w", key, err)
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
