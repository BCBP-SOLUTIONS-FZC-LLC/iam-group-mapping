package service_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// testLogger returns nil, which port.SlogStyleLogger treats identically to
// a real Logger's zero value — falling back to the top-level slog
// functions, exactly like the discard logger this replaced.
func testLogger() port.Logger {
	return nil
}

func testMetrics(t *testing.T) *observability.Metrics {
	t.Helper()
	m, err := observability.NewMetricsOn(prometheus.NewRegistry())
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
	d.svc = service.NewGroupMappingService(d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo, fakeResolver{d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo}, d.cache, d.catalog, nil, testMetrics(t), testLogger(), tracer)
	return d
}

func TestReplaceDeptRoleMappings_RejectsInvalidRole(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptRoleMapping{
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

	result, err := d.svc.ReplaceDeptRoleMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptRoleMapping{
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

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

// TestReplaceTenantRoleMappings_RejectsMemberRole verifies that when the
// RolesCatalogClient reports a role as non-assignable (e.g. the member role),
// the service returns ErrInvalidRole and never calls the repository.
// ADR-0009: member-role rejection is now a service-layer concern driven by
// the catalog, not a fixed enum check.
func TestReplaceTenantRoleMappings_RejectsMemberRole(t *testing.T) {
	memberID := uuid.MustParse("00000001-0000-0000-0000-000000000004")
	// Configure a RolesCatalogClient that marks memberID as non-assignable.
	rolesCatalog := newFakeRolesCatalogClient(domain.CatalogRole{
		ID:           memberID,
		Name:         domain.MemberRoleName,
		IsActive:     true,
		IsAssignable: false, // catalog-authoritative: member is never assignable
	})

	d := &testDeps{
		deptRoleRepo:   newFakeDeptRoleRepo(),
		tenantRoleRepo: newFakeTenantRoleRepo(),
		deptRepo:       newFakeDeptRepo(),
		cache:          newFakeCache(),
		catalog:        newFakeCatalogClient(),
	}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	d.svc = service.NewGroupMappingService(d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo, fakeResolver{d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo}, d.cache, d.catalog, rolesCatalog, testMetrics(t), testLogger(), tracer)

	tenantID := uuid.New()
	_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, testOwner, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "everyone", RoleID: memberID, RoleName: domain.MemberRoleName},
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

	result, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, testOwner, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "tender-admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
		{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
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

	_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), uuid.New(), testOwner, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceDeptMappings_RejectsUncatalogedDepartment(t *testing.T) {
	financeID, engineeringID := uuid.New(), uuid.New()
	d := newTestDepsWithMetrics(t, financeID) // engineeringID is not active
	tenantID := uuid.New()

	_, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptMapping{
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

	_, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptMapping{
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

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptMapping{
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

	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptMapping{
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

	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
	})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

func TestReplaceDeptMappings_EmptyBody_SkipsCatalogCall(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptMapping{})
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

	result, err := d.svc.ReplaceDeptMappings(context.Background(), tenantID, testOwner, []domain.GroupDeptMapping{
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
		{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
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

	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptRoleMapping{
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
	if d.deptRoleRepo.resolveCalls != 2 {
		t.Fatalf("expected the repository to be read on every call, got %d calls", d.deptRoleRepo.resolveCalls)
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
		{KeycloakGroupName: "tender-admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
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

func TestResolveGroups_RepositoryError(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.deptRoleRepo.resolveErr = errors.New("db unavailable")

	_, err := d.svc.ResolveGroups(context.Background(), uuid.New(), []string{"anyone"})
	if err == nil {
		t.Fatal("expected the repository error to propagate")
	}
}

// TestResolveGroups_BlankOrNoGroups_SkipsDatabase verifies that a request
// with nothing resolvable returns an empty (non-nil) resolution without a
// database round trip.
func TestResolveGroups_BlankOrNoGroups_SkipsDatabase(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	for _, groups := range [][]string{nil, {}, {"", "   "}} {
		result, err := d.svc.ResolveGroups(context.Background(), uuid.New(), groups)
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", groups, err)
		}
		if result.DeptMappings == nil || result.DeptRoleMappings == nil || result.TenantRoleMappings == nil {
			t.Fatalf("expected non-nil empty slices for %q, got %+v", groups, result)
		}
	}
	if d.deptRoleRepo.resolveCalls != 0 {
		t.Fatalf("expected no repository reads, got %d", d.deptRoleRepo.resolveCalls)
	}
}

// TestResolveGroups_TrimsAndDedupesGroupNames verifies that padded and
// duplicated names still match exactly once.
func TestResolveGroups_TrimsAndDedupesGroupNames(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	d.deptRoleRepo.byTenant[tenantID] = []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "Senior-Engineers", RoleCode: domain.Reviewer},
	}
	result, err := d.svc.ResolveGroups(context.Background(), tenantID, []string{"  senior-engineers ", "SENIOR-ENGINEERS"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.DeptRoleMappings) != 1 {
		t.Fatalf("expected exactly one match, got %+v", result.DeptRoleMappings)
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

// TestReplaceTenantRoleMappings_OwnershipRules covers the rule that only a
// tenant_owner may grant, change, or remove tenant_owner group mappings; a
// tenant_admin may manage everything else.
func TestReplaceTenantRoleMappings_OwnershipRules(t *testing.T) {
	admin := domain.Actor{UserID: "admin-1", Roles: []string{"tenant_admin"}}
	owner := domain.Actor{UserID: "owner-1", Roles: []string{"tenant_owner"}}
	existing := []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
		{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}

	cases := map[string]struct {
		actor   domain.Actor
		desired []domain.GroupTenantRoleMapping
		denied  bool
	}{
		"admin grants tenant_owner": {admin, []domain.GroupTenantRoleMapping{
			{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
			{KeycloakGroupName: "my-group", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
		}, true},
		"admin removes tenant_owner by omission": {admin, []domain.GroupTenantRoleMapping{
			{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		}, true},
		"admin manages admins, owner untouched": {admin, []domain.GroupTenantRoleMapping{
			{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
			{KeycloakGroupName: "ops", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
			{KeycloakGroupName: "tenders", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
		}, false},
		"owner grants tenant_owner": {owner, []domain.GroupTenantRoleMapping{
			{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
			{KeycloakGroupName: "co-owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
		}, false},
		"owner removes tenant_owner": {owner, []domain.GroupTenantRoleMapping{}, false},
	}
	// The ownership-rules guard now uses RoleID (UUID) comparison and requires
	// the tenant_owner role UUID from the gm:roles cache (lookupOwnerRoleID).
	// Wire a catalog that returns the roles used in this test so the guard fires.
	ownerRulesCatalog := newFakeRolesCatalogClient(
		domain.CatalogRole{ID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), Name: domain.TenantOwnerRoleName, IsActive: true, IsAssignable: true},
		domain.CatalogRole{ID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), Name: domain.TenantAdminRoleName, IsActive: true, IsAssignable: true},
		domain.CatalogRole{ID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), Name: domain.TenderAdminRoleName, IsActive: true, IsAssignable: true},
	)

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := newTestDepsWithMetrics(t)
			d.svc = service.NewGroupMappingService(
				d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo,
				fakeResolver{d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo},
				d.cache, d.catalog, ownerRulesCatalog,
				testMetrics(t), testLogger(), nooptrace.NewTracerProvider().Tracer("test"),
			)
			tenantID := uuid.New()
			d.tenantRoleRepo.byTenant[tenantID] = append([]domain.GroupTenantRoleMapping{}, existing...)

			_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, tc.actor, tc.desired)
			code, _ := domain.CodeOf(err)
			if tc.denied {
				if code != domain.ErrCodeRoleAssignmentDenied {
					t.Fatalf("expected role_assignment_forbidden, got %v", err)
				}
				if len(d.tenantRoleRepo.byTenant[tenantID]) != len(existing) {
					t.Fatalf("expected a denied write to change nothing, got %+v", d.tenantRoleRepo.byTenant[tenantID])
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

// TestReplace_WriteMetricClassifiesClientOutcomes verifies a rejected write
// (403/409/…) is counted as "rejected", not "error", so the write-path
// error-rate SLO only sees server-side failures.
func TestReplace_WriteMetricClassifiesClientOutcomes(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"forbidden": {domain.ErrRoleAssignmentForbidden, "rejected"},
		"conflict":  {domain.NewError(domain.ErrCodeConflict, "x"), "rejected"},
		"db down":   {domain.ErrDBUnavailable, "error"},
		"unknown":   {errors.New("boom"), "error"},
		"canceled":  {fmt.Errorf("query: %w", context.Canceled), "canceled"},
	} {
		t.Run(name, func(t *testing.T) {
			reg := prometheus.NewRegistry()
			metrics, err := observability.NewMetricsOn(reg)
			if err != nil {
				t.Fatalf("metrics: %v", err)
			}
			repo := newFakeDeptRoleRepo()
			repo.replaceErr = tc.err
			tr, dr := newFakeTenantRoleRepo(), newFakeDeptRepo()
			svc := service.NewGroupMappingService(repo, tr, dr, fakeResolver{repo, tr, dr}, newFakeCache(), newFakeCatalogClient(), nil, metrics, testLogger(), nooptrace.NewTracerProvider().Tracer("test"))
			_, _ = svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, nil)

			if got := writesWithResult(t, reg, tc.want); got != 1 {
				t.Fatalf("expected writes_total{result=%q} = 1, got %v", tc.want, got)
			}
		})
	}
}

func writesWithResult(t *testing.T, reg *prometheus.Registry, result string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var total float64
	for _, f := range families {
		if f.GetName() != "iam_group_mapping_writes_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "result" && l.GetValue() == result {
					total += m.GetCounter().GetValue()
				}
			}
		}
	}
	return total
}

// TestReplace_InvalidatesCacheEvenAfterClientCancels: the write committed,
// so the fence must still be written when the request context is canceled
// right after the commit — and a persistent failure is retried once and
// counted.
func TestReplace_InvalidatesCacheEvenAfterClientCancels(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	ctx, cancel := context.WithCancel(context.Background())
	d.deptRoleRepo.afterReplace = cancel
	if _, err := d.svc.ReplaceDeptRoleMappings(ctx, uuid.New(), testOwner, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.cache.invalidateCalls != 1 || d.cache.invalidateCtxErrs[0] != nil {
		t.Fatalf("expected one invalidation on a live context, got calls=%d ctxErrs=%v", d.cache.invalidateCalls, d.cache.invalidateCtxErrs)
	}

	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	repo, tr, dr, cache := newFakeDeptRoleRepo(), newFakeTenantRoleRepo(), newFakeDeptRepo(), newFakeCache()
	cache.invalidateErr = errors.New("valkey down")
	svc := service.NewGroupMappingService(repo, tr, dr, fakeResolver{repo, tr, dr}, cache, newFakeCatalogClient(), nil, metrics, testLogger(), nooptrace.NewTracerProvider().Tracer("test"))
	if _, err := svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, nil); err != nil {
		t.Fatalf("a failed invalidation must not fail the committed write: %v", err)
	}
	if cache.invalidateCalls != 2 {
		t.Fatalf("expected one retry (2 attempts), got %d", cache.invalidateCalls)
	}
	if got := counterValue(t, reg, "iam_group_mapping_cache_invalidation_failures_total"); got != 1 {
		t.Fatalf("expected invalidation failure counted once, got %v", got)
	}
}

func TestReplaceDeptMappings_CatalogFailureKeepsCause(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.catalog.unavailable = true
	_, err := d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptMapping{{KeycloakGroupName: "g", DepartmentID: uuid.New()}})
	if code, _ := domain.CodeOf(err); code != domain.ErrCodeCatalogUnavailable {
		t.Fatalf("expected catalog_service_unavailable, got %v", err)
	}
	var de *domain.Error
	if !errors.As(err, &de) || de.Cause == nil || de.Cause.Error() != "catalog unavailable" {
		t.Fatalf("expected the catalog client's error preserved as the cause, got %#v", de)
	}
}

func TestResolveGroups_CanceledCountsAsCanceled(t *testing.T) {
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	repo, tr, dr := newFakeDeptRoleRepo(), newFakeTenantRoleRepo(), newFakeDeptRepo()
	repo.resolveErr = context.Canceled
	svc := service.NewGroupMappingService(repo, tr, dr, fakeResolver{repo, tr, dr}, newFakeCache(), newFakeCatalogClient(), nil, metrics, testLogger(), nooptrace.NewTracerProvider().Tracer("test"))
	if _, err := svc.ResolveGroups(context.Background(), uuid.New(), []string{"g"}); err == nil {
		t.Fatal("expected an error")
	}
	if got := labeledCounter(t, reg, "iam_group_mapping_resolution_calls_total", "canceled"); got != 1 {
		t.Fatalf("expected resolution_calls_total{result=canceled}=1, got %v", got)
	}
	if got := labeledCounter(t, reg, "iam_group_mapping_resolution_calls_total", "error"); got != 0 {
		t.Fatalf("a cancellation must not count as an error, got %v", got)
	}
}

func counterValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() == name {
			return f.GetMetric()[0].GetCounter().GetValue()
		}
	}
	return 0
}

func labeledCounter(t *testing.T, reg *prometheus.Registry, name, result string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var total float64
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "result" && l.GetValue() == result {
					total += m.GetCounter().GetValue()
				}
			}
		}
	}
	return total
}

// TestReplaceTenantRoleMappings_DuplicateKeysRejectedBeforeOwnerGuard: a
// non-owner submitting "Owners"/tenant_owner alongside "owners"/tenant_admin
// would satisfy the owner guard with the first entry while the second
// re-roles the same group — the service must reject it itself, without
// relying on the HTTP DTO.
func TestReplaceTenantRoleMappings_DuplicateKeysRejectedBeforeOwnerGuard(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	tenantID := uuid.New()
	if _, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, testOwner, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	admin := domain.Actor{UserID: "admin", Roles: []string{"tenant_admin"}}
	_, err := d.svc.ReplaceTenantRoleMappings(context.Background(), tenantID, admin, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
		{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	})
	if code, _ := domain.CodeOf(err); code != domain.ErrCodeInvalidRequest {
		t.Fatalf("expected invalid_request for keys that fold together, got %v", err)
	}
}

// TestReplace_UncertainOutcomeStillInvalidates: a cancellation or timeout
// may have raced a COMMIT the server applied, so the cache is fenced
// anyway; a plain rejection is not.
func TestReplace_UncertainOutcomeStillInvalidates(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		invalidate bool
	}{
		"canceled":         {fmt.Errorf("commit: %w", context.Canceled), true},
		"deadline":         {fmt.Errorf("commit: %w", context.DeadlineExceeded), true},
		"stmt timeout":     {domain.NewError(domain.ErrCodeTimeout, "x"), false},
		"wrapped deadline": {domain.WithCause(domain.ErrCodeTimeout, "x", context.DeadlineExceeded), true},
		"conflict":         {domain.NewError(domain.ErrCodeConflict, "x"), false},
		"db down":          {domain.ErrDBUnavailable, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTestDepsWithMetrics(t)
			d.deptRoleRepo.replaceErr = tc.err
			_, _ = d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, nil)
			if got := d.cache.invalidateCalls > 0; got != tc.invalidate {
				t.Fatalf("invalidated=%v, want %v", got, tc.invalidate)
			}
		})
	}
}

// TestReplace_WriteConcurrencyBounded: with one write slot, a second
// concurrent write waits (holding no repository call) and fails with the
// context error when its deadline passes — writes can never occupy the pool.
func TestReplace_WriteConcurrencyBounded(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.svc.SetWriteConcurrency(1)
	block, entered := make(chan struct{}), make(chan struct{})
	d.deptRoleRepo.afterReplace = func() { close(entered); <-block }

	done := make(chan error, 1)
	go func() {
		_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, nil)
		done <- err
	}()
	<-entered // first write holds the only slot

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := d.svc.ReplaceDeptRoleMappings(ctx, uuid.New(), testOwner, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the queued write to time out, got %v", err)
	}
	if d.deptRoleRepo.replaceCalls != 1 {
		t.Fatalf("the queued write must not reach the repository, calls=%d", d.deptRoleRepo.replaceCalls)
	}
	d.deptRoleRepo.afterReplace = nil
	close(block)
	if err := <-done; err != nil {
		t.Fatalf("first write: %v", err)
	}
}
