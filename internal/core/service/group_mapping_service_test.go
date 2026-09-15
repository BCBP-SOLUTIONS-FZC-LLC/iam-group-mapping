package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/service"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
)

// testLogger returns nil, which port.SlogStyleLogger treats identically to
// a real Logger's zero value — falling back to the top-level slog
// functions, exactly like the discard logger this replaced.
func testLogger() port.Logger {
	return nil
}

func testMetrics(t *testing.T) *observability.Metrics {
	t.Helper()
	m, err := observability.NewMetricsOn(prometheus.NewRegistry(), "iam", "test")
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
func newTestDepsWithMetrics(t *testing.T, catalogActive ...uuid.UUID) *testDeps {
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
		{KeycloakGroupName: "reviewers", RoleCode: "bogus"},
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
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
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
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceTenantRoleMappings_RejectsMemberRole(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "everyone", RoleCode: domain.Member},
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
		{KeycloakGroupName: "tender-admins", RoleCode: domain.TenderAdmin},
		{KeycloakGroupName: "owners", RoleCode: domain.TenantOwner},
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
		{KeycloakGroupName: "owners", RoleCode: domain.TenantOwner},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceDeptMappings_RejectsUncatalogedDepartment(t *testing.T) {
	financeID, engineeringID := uuid.New(), uuid.New()
	d := newTestDepsWithMetrics(t, financeID) // engineeringID is not active
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "eng-team", DepartmentID: engineeringID},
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
	financeID := uuid.New()
	d := newTestDepsWithMetrics(t, financeID)
	d.catalog.unavailable = true
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
	})
	code, ok := domain.CodeOf(err)
	if !ok || code != domain.ErrCodeCatalogUnavailable {
		t.Fatalf("expected catalog_service_unavailable, got %v", err)
	}
}

func TestReplaceDeptMappings_Success(t *testing.T) {
	financeID := uuid.New()
	d := newTestDepsWithMetrics(t, financeID)
	tenantID := uuid.New()

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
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
	financeID := uuid.New()
	d := newTestDepsWithMetrics(t, financeID)

	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team"}, // DepartmentID left as uuid.Nil
	})
	if err == nil {
		t.Fatal("expected a validation error for a nil department_id")
	}
	if d.deptRepo.replaceCalls != 0 {
		t.Fatalf("expected repository not to be called on validation failure, got %d calls", d.deptRepo.replaceCalls)
	}
	if d.catalog.calls != 0 {
		t.Fatalf("expected the catalog service not to be called on validation failure, got %d calls", d.catalog.calls)
	}
}

func TestReplaceDeptMappings_RepositoryError(t *testing.T) {
	financeID := uuid.New()
	d := newTestDepsWithMetrics(t, financeID)
	d.deptRepo.replaceErr = errors.New("db unavailable")

	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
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

func TestReplaceDeptMappings_DuplicateDepartmentIDsDeduped(t *testing.T) {
	financeID := uuid.New()
	d := newTestDepsWithMetrics(t, financeID)
	tenantID := uuid.New()

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "team-a", DepartmentID: financeID},
		{KeycloakGroupName: "team-b", DepartmentID: financeID},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 2 {
		t.Fatalf("expected 2 mappings, got %d", len(result))
	}
	if d.catalog.calls != 1 {
		t.Fatalf("expected exactly 1 catalog call regardless of duplicate department ids, got %d", d.catalog.calls)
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

// ── GM-1/GM-3/GM-6 cache-aside behavior (gm:mappings:{tenant}:local) ───────
//
// LLD §6.2/GM-D3: this cache backs the tenant-admin GET reads, NOT GM-I1's
// resolution call (see the ResolveGroups tests further down, which assert
// the opposite — no cache interaction at all).

func TestGetDeptRoleMappings_CacheMiss_PopulatesCache(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	}

	result, err := d.svc.GetDeptRoleMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 1 || result[0].KeycloakGroupName != "reviewers" {
		t.Fatalf("unexpected result: %+v", result)
	}
	if d.cache.setCalls != 1 {
		t.Fatalf("expected the snapshot to be cached on a miss, got %d set calls", d.cache.setCalls)
	}
	if d.deptRoleRepo.getCalls != 1 || d.tenantRoleRepo.getCalls != 1 || d.deptRepo.getCalls != 1 {
		t.Fatal("expected all three tables to be read to build the shared snapshot")
	}
}

func TestGetDeptMappings_CacheHit_SkipsDatabase(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.cache.mappings[tenantID] = domain.GroupResolution{
		DeptMappings:       []domain.GroupDeptMapping{{KeycloakGroupName: "finance-team", DepartmentID: uuid.New()}},
		DeptRoleMappings:   []domain.GroupDeptRoleMapping{},
		TenantRoleMappings: []domain.GroupTenantRoleMapping{},
	}

	result, err := d.svc.GetDeptMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 dept mapping from cache, got %+v", result)
	}
	if d.deptRoleRepo.getCalls != 0 || d.tenantRoleRepo.getCalls != 0 || d.deptRepo.getCalls != 0 {
		t.Fatal("expected no database calls on a cache hit")
	}
	if d.cache.setCalls != 0 {
		t.Fatal("expected no cache writes on a hit")
	}
}

func TestGetTenantRoleMappings_CacheReadErrorFallsBackToDatabase(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.cache.getMappingsErr = errors.New("valkey unreachable")
	d.tenantRoleRepo.byTenant[tenantID] = []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "owners", RoleCode: domain.TenantOwner},
	}

	result, err := d.svc.GetTenantRoleMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected the cache-read error to fall through to the database, got %+v", result)
	}
}

func TestGetDeptRoleMappings_CachePopulationErrorIsNonFatal(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.cache.setMappingsErr = errors.New("valkey unreachable")
	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	}

	result, err := d.svc.GetDeptRoleMappings(context.Background(), tenantID)
	if err != nil {
		t.Fatalf("expected a cache population failure to be logged, not returned: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected the result to still be correct despite the cache write failure, got %+v", result)
	}
}

func TestGetDeptRoleMappings_SnapshotLoadError(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.deptRoleRepo.getErr = errors.New("db unavailable")

	_, err := d.svc.GetDeptRoleMappings(context.Background(), uuid.New())
	if err == nil {
		t.Fatal("expected the snapshot load error to propagate")
	}
}

func TestReplaceDeptRoleMappings_CacheInvalidationFailureIsNonFatal(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.cache.invalidateErr = errors.New("valkey unreachable")

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("expected a cache invalidation failure to be logged, not returned: %v", err)
	}
}

// ── GM-I1 resolution — deliberately NOT cache-aside (LLD §6.2, GM-D3) ──────

func TestResolveGroups_NeverUsesTheMappingsCache(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	// Pre-warm the gm:mappings cache the way a prior GM-1 read would —
	// ResolveGroups must ignore it entirely and read the tables directly.
	d.cache.mappings[tenantID] = domain.GroupResolution{
		DeptRoleMappings:   []domain.GroupDeptRoleMapping{{KeycloakGroupName: "stale-cached-only", RoleCode: domain.Reviewer}},
		DeptMappings:       []domain.GroupDeptMapping{},
		TenantRoleMappings: []domain.GroupTenantRoleMapping{},
	}
	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "senior-engineers", RoleCode: domain.Reviewer},
	}

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.DeptRoleMappings) != 1 || result.DeptRoleMappings[0].KeycloakGroupName != "senior-engineers" {
		t.Fatalf("expected the live DB row, not the stale cached one, got %+v", result.DeptRoleMappings)
	}
	if d.cache.getCalls != 0 || d.cache.setCalls != 0 {
		t.Fatalf("expected zero cache interaction from ResolveGroups, got getCalls=%d setCalls=%d", d.cache.getCalls, d.cache.setCalls)
	}

	// Calling it again must read the database again — there is no
	// memoization anywhere in this path.
	if _, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers"}); err != nil {
		t.Fatalf("unexpected error on second call: %v", err)
	}
	if d.deptRoleRepo.getCalls != 2 {
		t.Fatalf("expected the repository to be read on every call, got %d calls", d.deptRoleRepo.getCalls)
	}
}

func TestResolveGroups_CaseInsensitiveMatchAcrossAllThreeTables(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "senior-engineers", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "junior-engineers", RoleCode: domain.Preparator},
	}
	d.tenantRoleRepo.byTenant[tenantID] = []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "tender-admins", RoleCode: domain.TenderAdmin},
	}
	d.deptRepo.byTenant[tenantID] = []domain.GroupDeptMapping{
		{KeycloakGroupName: "senior-engineers", DepartmentID: uuid.New()},
	}

	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"senior-engineers", "Tender-Admins"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result.DeptRoleMappings) != 1 || result.DeptRoleMappings[0].KeycloakGroupName != "senior-engineers" {
		t.Fatalf("expected exactly the senior-engineers dept role mapping, got %+v", result.DeptRoleMappings)
	}
	if len(result.TenantRoleMappings) != 1 || result.TenantRoleMappings[0].KeycloakGroupName != "tender-admins" {
		t.Fatalf("expected case-insensitive match for Tender-Admins, got %+v", result.TenantRoleMappings)
	}
	if len(result.DeptMappings) != 1 {
		t.Fatalf("expected exactly 1 dept mapping, got %+v", result.DeptMappings)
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
