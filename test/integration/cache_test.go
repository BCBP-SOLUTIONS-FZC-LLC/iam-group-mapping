//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

func TestCache_MappingsRoundTrip(t *testing.T) {
	cache := valkey.NewCache(redisC)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || hit {
		t.Fatalf("expected a miss before any Set, got hit=%v err=%v", hit, err)
	}

	snapshot := domain.GroupResolution{
		DeptMappings:       []domain.GroupDeptMapping{{KeycloakGroupName: "eng", DepartmentID: uuid.New()}},
		DeptRoleMappings:   []domain.GroupDeptRoleMapping{{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer}},
		TenantRoleMappings: []domain.GroupTenantRoleMapping{{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}},
	}
	if err := cache.SetMappings(ctx, tenantID, snapshot); err != nil {
		t.Fatalf("set mappings: %v", err)
	}

	got, hit, err := cache.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get mappings: %v", err)
	}
	if !hit {
		t.Fatal("expected a hit after Set")
	}
	if len(got.DeptMappings) != 1 || len(got.DeptRoleMappings) != 1 || len(got.TenantRoleMappings) != 1 {
		t.Fatalf("unexpected snapshot round-trip: %+v", got)
	}

	if err := cache.InvalidateMappings(ctx, tenantID); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || hit {
		t.Fatalf("expected a miss after invalidation, got hit=%v err=%v", hit, err)
	}
}

func TestCache_DepartmentsRoundTrip(t *testing.T) {
	cache := valkey.NewCache(redisC)
	ctx := context.Background()

	departments := []domain.DepartmentValidity{
		{Code: "finance", Name: "Finance", Active: true},
		{Code: "legacy", Name: "Legacy", Active: false},
	}
	if err := cache.SetDepartments(ctx, departments); err != nil {
		t.Fatalf("set departments: %v", err)
	}

	got, hit, err := cache.GetDepartments(ctx)
	if err != nil || !hit {
		t.Fatalf("expected a hit, got hit=%v err=%v", hit, err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 departments, got %d", len(got))
	}
}

func TestCache_Ping(t *testing.T) {
	cache := valkey.NewCache(redisC)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cache.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
}

func TestCache_GetDepartments_MissBeforeAnySet(t *testing.T) {
	cache := valkey.NewCache(redisC)
	ctx := context.Background()

	// Other tests in this package may have already populated
	// gm:departments (it's a single global key, not tenant-scoped); clear
	// it first so this test observes a genuine miss regardless of order.
	redisC.Del(ctx, "gm:departments")

	if _, hit, err := cache.GetDepartments(ctx); err != nil || hit {
		t.Fatalf("expected a miss on a key that was never set, got hit=%v err=%v", hit, err)
	}
}

// brokenCache returns a Cache pointed at a port that refuses connections
// immediately (nothing listens on TCP port 1), so every operation fails
// deterministically without disturbing the shared redisC used by every
// other test in this package.
func brokenCache() *valkey.Cache {
	return valkey.NewCache(valkey.NewClient(valkey.ClientConfig{Addr: "127.0.0.1:1"}))
}

func TestCache_GetDepartments_ConnectionError(t *testing.T) {
	if _, _, err := brokenCache().GetDepartments(context.Background()); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_SetDepartments_ConnectionError(t *testing.T) {
	if err := brokenCache().SetDepartments(context.Background(), []domain.DepartmentValidity{{Code: "finance"}}); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_GetMappings_ConnectionError(t *testing.T) {
	if _, _, err := brokenCache().GetMappings(context.Background(), uuid.New()); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_SetMappings_ConnectionError(t *testing.T) {
	if err := brokenCache().SetMappings(context.Background(), uuid.New(), domain.NewGroupResolution()); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_InvalidateMappings_ConnectionError(t *testing.T) {
	if err := brokenCache().InvalidateMappings(context.Background(), uuid.New()); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_InvalidateDepartments_ConnectionError(t *testing.T) {
	if err := brokenCache().InvalidateDepartments(context.Background()); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_InvalidateDepartments_DeletesKey(t *testing.T) {
	ctx := context.Background()
	cache := valkey.NewCache(redisC)

	// Seed a departments entry.
	if err := cache.SetDepartments(ctx, []domain.DepartmentValidity{{Code: "eng"}}); err != nil {
		t.Fatalf("seed gm:departments: %v", err)
	}
	// Confirm it is present.
	if _, ok, err := cache.GetDepartments(ctx); err != nil || !ok {
		t.Fatalf("expected departments to be cached after Set: ok=%v err=%v", ok, err)
	}

	// Invalidate.
	if err := cache.InvalidateDepartments(ctx); err != nil {
		t.Fatalf("InvalidateDepartments: %v", err)
	}

	// Key must now be absent.
	if _, ok, err := cache.GetDepartments(ctx); err != nil || ok {
		t.Fatalf("expected cache miss after InvalidateDepartments: ok=%v err=%v", ok, err)
	}
}

func TestCache_InvalidateDepartments_IdempotentOnMissingKey(t *testing.T) {
	// DEL on an absent key must not return an error.
	if err := valkey.NewCache(redisC).InvalidateDepartments(context.Background()); err != nil {
		t.Fatalf("InvalidateDepartments on missing key returned error: %v", err)
	}
}

func TestCache_Ping_ConnectionError(t *testing.T) {
	if err := brokenCache().Ping(context.Background()); err == nil {
		t.Fatal("expected a connection error")
	}
}

func TestCache_GetDepartments_MalformedCacheValue(t *testing.T) {
	ctx := context.Background()
	if err := redisC.Set(ctx, "gm:departments", "not valid json", 0).Err(); err != nil {
		t.Fatalf("corrupt the cache value: %v", err)
	}
	defer redisC.Del(ctx, "gm:departments")

	cache := valkey.NewCache(redisC)
	if _, _, err := cache.GetDepartments(ctx); err == nil {
		t.Fatal("expected an unmarshal error for a corrupted cache value")
	}
}

func TestCache_GetMappings_MalformedCacheValue(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	key := "gm:mappings:" + tenantID.String() + ":local"
	if err := redisC.Set(ctx, key, "not valid json", 0).Err(); err != nil {
		t.Fatalf("corrupt the cache value: %v", err)
	}

	cache := valkey.NewCache(redisC)
	if _, _, err := cache.GetMappings(ctx, tenantID); err == nil {
		t.Fatal("expected an unmarshal error for a corrupted cache value")
	}
}
