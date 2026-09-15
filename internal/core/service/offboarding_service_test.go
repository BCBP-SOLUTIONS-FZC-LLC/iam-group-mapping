package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/service"
)

func newTestOffboardingService(t *testing.T) (*service.OffboardingService, *fakeDeptRoleRepo, *fakeTenantRoleRepo, *fakeDeptRepo, *fakeCache) {
	deptRoleRepo := newFakeDeptRoleRepo()
	tenantRoleRepo := newFakeTenantRoleRepo()
	deptRepo := newFakeDeptRepo()
	cache := newFakeCache()
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	svc := service.NewOffboardingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, testMetrics(t), testLogger(), tracer)
	return svc, deptRoleRepo, tenantRoleRepo, deptRepo, cache
}

func TestHandleTenantOffboarded_DeletesAllThreeTablesAndInvalidatesCache(t *testing.T) {
	svc, deptRoleRepo, tenantRoleRepo, deptRepo, cache := newTestOffboardingService(t)
	tenantID := uuid.New()

	deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{{KeycloakGroupName: "a"}}
	tenantRoleRepo.byTenant[tenantID] = []domain.GroupTenantRoleMapping{{KeycloakGroupName: "b"}}
	deptRepo.byTenant[tenantID] = []domain.GroupDeptMapping{{KeycloakGroupName: "c"}}
	cache.mappings[tenantID] = domain.NewGroupResolution()

	if err := svc.HandleTenantOffboarded(context.Background(), tenantID); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if _, ok := deptRoleRepo.byTenant[tenantID]; ok {
		t.Fatal("expected dept role mappings to be deleted")
	}
	if _, ok := tenantRoleRepo.byTenant[tenantID]; ok {
		t.Fatal("expected tenant role mappings to be deleted")
	}
	if _, ok := deptRepo.byTenant[tenantID]; ok {
		t.Fatal("expected dept mappings to be deleted")
	}
	if _, ok := cache.mappings[tenantID]; ok {
		t.Fatal("expected mappings cache to be invalidated")
	}
}

func TestHandleTenantOffboarded_IsIdempotent(t *testing.T) {
	svc, deptRoleRepo, tenantRoleRepo, deptRepo, _ := newTestOffboardingService(t)
	tenantID := uuid.New()
	deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{{KeycloakGroupName: "a"}}

	if err := svc.HandleTenantOffboarded(context.Background(), tenantID); err != nil {
		t.Fatalf("unexpected error on first call: %v", err)
	}
	// Second call for the same tenant, e.g. a duplicate/redelivered event
	// that reached the service layer: every repository now has nothing to
	// delete, and that must not be an error.
	if err := svc.HandleTenantOffboarded(context.Background(), tenantID); err != nil {
		t.Fatalf("unexpected error on second (idempotent) call: %v", err)
	}

	_, _ = tenantRoleRepo, deptRepo
}

func TestHandleTenantOffboarded_PropagatesRepositoryError(t *testing.T) {
	svc, deptRoleRepo, _, _, _ := newTestOffboardingService(t)
	tenantID := uuid.New()
	wantErr := errors.New("db unavailable")
	deptRoleRepo.deleteErr = wantErr

	err := svc.HandleTenantOffboarded(context.Background(), tenantID)
	if err == nil || !errors.Is(err, wantErr) {
		t.Fatalf("expected wrapped repository error, got %v", err)
	}
}

func TestHandleTenantOffboarded_PropagatesTenantRoleRepositoryError(t *testing.T) {
	svc, _, tenantRoleRepo, _, _ := newTestOffboardingService(t)
	wantErr := errors.New("db unavailable")
	tenantRoleRepo.deleteErr = wantErr

	err := svc.HandleTenantOffboarded(context.Background(), uuid.New())
	if err == nil || !errors.Is(err, wantErr) {
		t.Fatalf("expected wrapped repository error, got %v", err)
	}
}

func TestHandleTenantOffboarded_PropagatesDeptRepositoryError(t *testing.T) {
	svc, _, _, deptRepo, _ := newTestOffboardingService(t)
	wantErr := errors.New("db unavailable")
	deptRepo.deleteErr = wantErr

	err := svc.HandleTenantOffboarded(context.Background(), uuid.New())
	if err == nil || !errors.Is(err, wantErr) {
		t.Fatalf("expected wrapped repository error, got %v", err)
	}
}

func TestHandleTenantOffboarded_CacheInvalidationFailureIsNonFatal(t *testing.T) {
	svc, _, _, _, cache := newTestOffboardingService(t)
	cache.invalidateErr = errors.New("valkey unreachable")

	if err := svc.HandleTenantOffboarded(context.Background(), uuid.New()); err != nil {
		t.Fatalf("expected a cache invalidation failure to be logged, not returned: %v", err)
	}
}
