package service_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	noopmetric "go.opentelemetry.io/otel/metric/noop"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testMetrics(t *testing.T) *observability.Metrics {
	m, err := observability.NewMetrics(noopmetric.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatalf("failed to build test metrics: %v", err)
	}
	return m
}

type testDeps struct {
	deptRoleRepo   *fakeDeptRoleRepo
	tenantRoleRepo *fakeTenantRoleRepo
	deptRepo       *fakeDeptRepo
	cache          *fakeCache
	catalog        *fakeCatalogClient
	svc            *service.GroupMappingService
}

// newTestDepsWithMetrics builds deps with real (noop-backed) metrics.
func newTestDepsWithMetrics(t *testing.T, catalogActive ...string) *testDeps {
	d := &testDeps{
		deptRoleRepo:   newFakeDeptRoleRepo(),
		tenantRoleRepo: newFakeTenantRoleRepo(),
		deptRepo:       newFakeDeptRepo(),
		cache:          newFakeCache(),
		catalog:        newFakeCatalogClient(catalogActive...),
	}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	d.svc = service.NewGroupMappingService(d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo, d.cache, d.catalog, testMetrics(t), testLogger(), tracer)
	return d
}

func TestReplaceDeptRoleMappings_RejectsInvalidRole(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), tenantID, []domain.GroupDeptRoleMapping{
		{GroupName: "reviewers", Department: "finance", DeptRole: "bogus"},
	})
	if err == nil {
		t.Fatal("expected validation error")
	}
	if code, ok := domain.CodeOf(err); !ok || code != domain.ErrCodeInvalidRequest {
		t.Fatalf("expected invalid_request, got %v", err)
	}
	if d.deptRoleRepo.replaceCalls != 0 {
		t.Fatalf("expected repository not to be called on validation failure, got %d calls", d.deptRoleRepo.replaceCalls)
	}
}

func TestReplaceDeptRoleMappings_Success_InvalidatesCache(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.cache.mappings[tenantID] = domain.NewGroupResolution()

	result, err := d.svc.ReplaceDeptRoleMappings(context.Background(), tenantID, []domain.GroupDeptRoleMapping{
		{GroupName: "reviewers", Department: "finance", DeptRole: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 mapping, got %d", len(result))
	}
	if _, stillCached := d.cache.mappings[tenantID]; stillCached {
		t.Fatal("expected mappings cache to be invalidated after write")
	}
	if d.cache.invalidateCalls != 1 {
		t.Fatalf("expected exactly 1 invalidate call, got %d", d.cache.invalidateCalls)
	}
}

func TestReplaceDeptRoleMappings_RepositoryError(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.deptRoleRepo.replaceErr = errors.New("db unavailable")

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), []domain.GroupDeptRoleMapping{
		{GroupName: "reviewers", Department: "finance", DeptRole: domain.Reviewer},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceTenantRoleMappings_RejectsMemberRole(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, []domain.GroupTenantRoleMapping{
		{GroupName: "everyone", TenantRole: domain.Member},
	})
	if !errors.Is(err, domain.ErrInvalidRole) {
		t.Fatalf("expected ErrInvalidRole, got %v", err)
	}
	if d.tenantRoleRepo.replaceCalls != 0 {
		t.Fatalf("expected repository not to be called, got %d calls", d.tenantRoleRepo.replaceCalls)
	}
}

func TestReplaceTenantRoleMappings_AllowsNonMemberRoles(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	result, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, []domain.GroupTenantRoleMapping{
		{GroupName: "tender-admins", TenantRole: domain.TenderAdmin},
		{GroupName: "owners", TenantRole: domain.TenantOwner},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 2 {
		t.Fatalf("expected 2 mappings, got %d", len(result))
	}
}

func TestReplaceTenantRoleMappings_RepositoryError(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.tenantRoleRepo.replaceErr = errors.New("db unavailable")

	_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), uuid.New(), []domain.GroupTenantRoleMapping{
		{GroupName: "owners", TenantRole: domain.TenantOwner},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceDeptMappings_RejectsUncatalogedDepartment(t *testing.T) {
	d := newTestDepsWithMetrics(t, "finance") // "engineering" is not active
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{GroupName: "eng-team", Department: "engineering"},
	})
	if err == nil {
		t.Fatal("expected department_not_in_catalog error")
	}
	code, ok := domain.CodeOf(err)
	if !ok || code != domain.ErrCodeDepartmentNotInCatalog {
		t.Fatalf("expected department_not_in_catalog, got %v", err)
	}
	if d.deptRepo.replaceCalls != 0 {
		t.Fatalf("expected repository not to be called when catalog validation fails, got %d calls", d.deptRepo.replaceCalls)
	}
}

func TestReplaceDeptMappings_CatalogUnavailable(t *testing.T) {
	d := newTestDepsWithMetrics(t, "finance")
	d.catalog.unavailable = true
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{GroupName: "finance-team", Department: "finance"},
	})
	code, ok := domain.CodeOf(err)
	if !ok || code != domain.ErrCodeCatalogUnavailable {
		t.Fatalf("expected catalog_service_unavailable, got %v", err)
	}
}

func TestReplaceDeptMappings_Success(t *testing.T) {
	d := newTestDepsWithMetrics(t, "finance")
	tenantID := uuid.New()

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{GroupName: "finance-team", Department: "finance"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 mapping, got %d", len(result))
	}
	if d.catalog.calls != 1 {
		t.Fatalf("expected catalog to be called exactly once, got %d", d.catalog.calls)
	}
}

func TestReplaceDeptMappings_RejectsInvalidMapping(t *testing.T) {
	d := newTestDepsWithMetrics(t, "finance")

	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), []domain.GroupDeptMapping{
		{GroupName: "finance-team", Department: "  "},
	})
	if err == nil {
		t.Fatal("expected a validation error for a blank department")
	}
	if d.deptRepo.replaceCalls != 0 {
		t.Fatalf("expected repository not to be called on validation failure, got %d calls", d.deptRepo.replaceCalls)
	}
	if d.catalog.calls != 0 {
		t.Fatalf("expected the catalog service not to be called on validation failure, got %d calls", d.catalog.calls)
	}
}

func TestReplaceDeptMappings_RepositoryError(t *testing.T) {
	d := newTestDepsWithMetrics(t, "finance")
	d.deptRepo.replaceErr = errors.New("db unavailable")

	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), []domain.GroupDeptMapping{
		{GroupName: "finance-team", Department: "finance"},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceDeptMappings_EmptyBody_SkipsCatalogCall(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 0 {
		t.Fatalf("expected 0 mappings, got %d", len(result))
	}
	if d.catalog.calls != 0 {
		t.Fatalf("expected the catalog service never to be called for an empty desired set, got %d calls", d.catalog.calls)
	}
}

func TestReplaceDeptMappings_DuplicateDepartmentCodesDeduped(t *testing.T) {
	d := newTestDepsWithMetrics(t, "finance")
	tenantID := uuid.New()

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{GroupName: "team-a", Department: "finance"},
		{GroupName: "team-b", Department: "finance"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 2 {
		t.Fatalf("expected 2 mappings, got %d", len(result))
	}
	if d.catalog.calls != 1 {
		t.Fatalf("expected exactly 1 catalog call regardless of duplicate department codes, got %d", d.catalog.calls)
	}
}

func TestGetters_NeverReturnNil(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	deptRoles, err := d.svc.GetDeptRoleMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if deptRoles == nil {
		t.Fatal("expected non-nil empty slice for tenant with no dept role mappings")
	}

	depts, err := d.svc.GetDeptMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if depts == nil {
		t.Fatal("expected non-nil empty slice for tenant with no dept mappings")
	}

	tenantRoles, err := d.svc.GetTenantRoleMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tenantRoles == nil {
		t.Fatal("expected non-nil empty slice for tenant with no tenant role mappings")
	}
}

func TestResolveGroups_CacheMiss_PopulatesCacheAndFilters(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{GroupName: "senior-engineers", Department: "engineering", DeptRole: domain.Reviewer},
		{GroupName: "junior-engineers", Department: "engineering", DeptRole: domain.Preparator},
	}
	d.tenantRoleRepo.byTenant[tenantID] = []domain.GroupTenantRoleMapping{
		{GroupName: "tender-admins", TenantRole: domain.TenderAdmin},
	}
	d.deptRepo.byTenant[tenantID] = []domain.GroupDeptMapping{
		{GroupName: "senior-engineers", Department: "engineering"},
	}

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers", "Tender-Admins"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.DeptRoleMappings) != 1 || result.DeptRoleMappings[0].GroupName != "senior-engineers" {
		t.Fatalf("expected exactly the senior-engineers dept role mapping, got %+v", result.DeptRoleMappings)
	}
	if len(result.TenantRoleMappings) != 1 || result.TenantRoleMappings[0].GroupName != "tender-admins" {
		t.Fatalf("expected case-insensitive match for Tender-Admins, got %+v", result.TenantRoleMappings)
	}
	if len(result.DeptMappings) != 1 {
		t.Fatalf("expected exactly 1 dept mapping, got %+v", result.DeptMappings)
	}

	if d.cache.setCalls != 1 {
		t.Fatalf("expected cache to be populated exactly once on miss, got %d", d.cache.setCalls)
	}
	if d.deptRoleRepo.getCalls != 1 || d.tenantRoleRepo.getCalls != 1 || d.deptRepo.getCalls != 1 {
		t.Fatalf("expected each repository to be read exactly once on cache miss")
	}
}

func TestResolveGroups_CacheHit_SkipsDatabase(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	d.cache.mappings[tenantID] = domain.GroupResolution{
		DeptRoleMappings: []domain.GroupDeptRoleMapping{
			{GroupName: "senior-engineers", Department: "engineering", DeptRole: domain.Reviewer},
		},
		DeptMappings:       []domain.GroupDeptMapping{},
		TenantRoleMappings: []domain.GroupTenantRoleMapping{},
	}

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.DeptRoleMappings) != 1 {
		t.Fatalf("expected 1 dept role mapping from cache, got %+v", result.DeptRoleMappings)
	}
	if d.deptRoleRepo.getCalls != 0 || d.tenantRoleRepo.getCalls != 0 || d.deptRepo.getCalls != 0 {
		t.Fatal("expected no database calls on cache hit")
	}
	if d.cache.setCalls != 0 {
		t.Fatal("expected no cache writes on a hit")
	}
}

func TestResolveGroups_CacheReadErrorFallsBackToDatabase(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.cache.getMappingsErr = errors.New("valkey unreachable")
	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{GroupName: "senior-engineers", Department: "engineering", DeptRole: domain.Reviewer},
	}

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.DeptRoleMappings) != 1 {
		t.Fatalf("expected the cache-read error to fall through to the database, got %+v", result)
	}
}

func TestResolveGroups_SnapshotLoadError(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.deptRoleRepo.getErr = errors.New("db unavailable")

	_, err := d.svc.ResolveGroups(context.Background(), uuid.New(), []string{"anyone"})
	if err == nil {
		t.Fatal("expected the snapshot load error to propagate")
	}
}

func TestResolveGroups_CachePopulationErrorIsNonFatal(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.cache.setMappingsErr = errors.New("valkey unreachable")
	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{GroupName: "senior-engineers", Department: "engineering", DeptRole: domain.Reviewer},
	}

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers"})
	if err != nil {
		t.Fatalf("expected a cache population failure to be logged, not returned: %v", err)
	}
	if len(result.DeptRoleMappings) != 1 {
		t.Fatalf("expected the result to still be correct despite the cache write failure, got %+v", result)
	}
}

func TestReplaceDeptRoleMappings_CacheInvalidationFailureIsNonFatal(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.cache.invalidateErr = errors.New("valkey unreachable")

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), []domain.GroupDeptRoleMapping{
		{GroupName: "reviewers", Department: "finance", DeptRole: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("expected a cache invalidation failure to be logged, not returned: %v", err)
	}
}

func TestResolveGroups_NoMatches_ReturnsEmptyNotNil(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"nonexistent-group"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.DeptMappings == nil || result.DeptRoleMappings == nil || result.TenantRoleMappings == nil {
		t.Fatalf("expected all three slices to be non-nil empty, got %+v", result)
	}
	if len(result.DeptMappings) != 0 || len(result.DeptRoleMappings) != 0 || len(result.TenantRoleMappings) != 0 {
		t.Fatalf("expected no matches, got %+v", result)
	}
}
