//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

func newTestService(t *testing.T, catalogSrv *httptest.Server) *service.GroupMappingService {
	t.Helper()
	return newAuditedTestService(t, catalogSrv, nil)
}

// newAuditedTestService is newTestService with the repositories recording
// audit entries through auditor (nil: none). It also wires a stub
// rolesCatalog that serves the platform-default roles so the owner-guard
// in ReplaceTenantRoleMappings is exercised correctly (ADR-0009: the guard
// uses RoleID comparison and needs a non-nil rolesCatalog to work).
func newAuditedTestService(t *testing.T, catalogSrv *httptest.Server, auditor *postgres.Auditor) *service.GroupMappingService {
	t.Helper()
	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool).WithAuditor(auditor)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool).WithAuditor(auditor)
	deptRepo := postgres.NewGroupDeptRepository(pgPool).WithAuditor(auditor)
	cache := valkey.NewCache(redisC)
	var logger port.Logger
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	metrics, err := observability.NewMetricsOn(prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	catalog := catalogclient.NewClient(catalogSrv.URL, catalogSrv.Client(), cache, metrics, logger, tracer)

	// Stub roles catalog: returns the platform-default roles with the UUIDs
	// the integration tests use. The UUIDs must match those passed to
	// ReplaceTenantRoleMappings in the test bodies so the owner guard fires.
	rolesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(defaultRolesBody()))
	}))
	t.Cleanup(rolesSrv.Close)
	rolesCatalog := catalogclient.NewRolesClient(rolesSrv.URL, rolesSrv.Client(), cache, metrics, logger, tracer)

	return service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, postgres.NewGroupResolutionRepository(pgPool), cache, catalog, rolesCatalog, metrics, logger, tracer)
}

// defaultRolesBody returns the CAT-I3 wire format for the platform-default
// roles. The UUIDs match those used by integration tests for owner/admin
// writes (00000001-0000-0000-0000-00000000000{1,2,3}).
func defaultRolesBody() string {
	return `{"roles":[` +
		`{"id":"00000001-0000-0000-0000-000000000001","name":"tenant_owner","display_name":"Tenant Owner","is_active":true,"is_assignable":true},` +
		`{"id":"00000001-0000-0000-0000-000000000002","name":"tenant_admin","display_name":"Tenant Admin","is_active":true,"is_assignable":true},` +
		`{"id":"00000001-0000-0000-0000-000000000003","name":"tender_admin","display_name":"Tender Admin","is_active":true,"is_assignable":true}` +
		`]}`
}

// catalogDepartmentsBody mirrors CAT-I1's exact wire shape (Catalog Service
// LLD §7.1): {"departments": [{"id","code","name","is_system","is_active","record_version"}], "as_of": "..."}.
func catalogDepartmentsBody(depts ...map[string]any) map[string]any {
	return map[string]any{"departments": depts, "as_of": "2026-08-13T10:00:00Z"}
}

func TestService_ReplaceDeptMappings_ValidatesAgainstRealCatalogService(t *testing.T) {
	financeID := uuid.New()
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(catalogDepartmentsBody(
			map[string]any{"id": financeID, "code": "FINANCE", "name": "Finance", "is_active": true},
		))
	}))
	defer catalogSrv.Close()

	svc := newTestService(t, catalogSrv)
	ctx := context.Background()
	tenantID := uuid.New()

	_, err := svc.ReplaceDeptMappings(ctx, tenantID, testOwner, []domain.GroupDeptMapping{
		{KeycloakGroupName: "eng", DepartmentID: uuid.New()}, // not in the catalog response above
	})
	code, ok := domain.CodeOf(err)
	if !ok || code != domain.ErrCodeDepartmentNotInCatalog {
		t.Fatalf("expected department_not_in_catalog, got %v", err)
	}

	result, err := svc.ReplaceDeptMappings(ctx, tenantID, testOwner, []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
	})
	if err != nil {
		t.Fatalf("unexpected error for a valid department: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 mapping, got %d", len(result))
	}
}

func TestService_ReplaceMappings_InvalidatesRealCache(t *testing.T) {
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(catalogDepartmentsBody())
	}))
	defer catalogSrv.Close()

	svc := newTestService(t, catalogSrv)
	ctx := context.Background()
	tenantID := uuid.New()

	// Warm gm:mappings:{tenant}:local via a GM-1 read (LLD §6.2: this cache
	// backs the admin GET reads, NOT GM-I1's resolution call — see
	// TestResolveGroups_NeverUsesTheMappingsCache in the unit suite for the
	// negative case).
	if _, err := svc.GetDeptRoleMappings(ctx, tenantID); err != nil {
		t.Fatalf("warm cache: %v", err)
	}

	cache := valkey.NewCache(redisC)
	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || !hit {
		t.Fatalf("expected cache to be warm before write, hit=%v err=%v", hit, err)
	}

	if _, err := svc.ReplaceDeptRoleMappings(ctx, tenantID, testOwner, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	}); err != nil {
		t.Fatalf("replace dept role mappings: %v", err)
	}

	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || hit {
		t.Fatalf("expected cache to be invalidated after write, hit=%v err=%v", hit, err)
	}
}
