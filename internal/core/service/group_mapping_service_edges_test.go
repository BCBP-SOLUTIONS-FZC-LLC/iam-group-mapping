package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// newTestDepsOn is newTestDepsWithMetrics over a caller-owned registry, so
// a test can read the writes_total series the service records.
func newTestDepsOn(t *testing.T, reg *prometheus.Registry, catalogActive ...uuid.UUID) *testDeps {
	t.Helper()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	d := &testDeps{
		deptRoleRepo:   newFakeDeptRoleRepo(),
		tenantRoleRepo: newFakeTenantRoleRepo(),
		deptRepo:       newFakeDeptRepo(),
		cache:          newFakeCache(),
		catalog:        newFakeCatalogClient(catalogActive...),
	}
	d.svc = service.NewGroupMappingService(d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo, fakeResolver{d.deptRoleRepo, d.tenantRoleRepo, d.deptRepo}, d.cache, d.catalog, nil, metrics, testLogger(), nooptrace.NewTracerProvider().Tracer("test"))
	return d
}

// writesFor returns writes_total{mapping_type, result}.
func writesFor(t *testing.T, reg *prometheus.Registry, mappingType, result string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != "iam_group_mapping_writes_total" {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["mapping_type"] != mappingType || labels["result"] != result {
				continue
			}
			return m.GetCounter().GetValue()
		}
	}
	return 0
}

// The service rejects keys that fold together itself, before any
// repository call, for GM-2 and GM-4 too (not only GM-5).
func TestReplace_DuplicateKeysRejectedBeforeRepository(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "Reviewers", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "reviewers", RoleCode: domain.Approver},
	})
	if code, _ := domain.CodeOf(err); code != domain.ErrCodeInvalidRequest {
		t.Fatalf("dept-role: expected invalid_request, got %v", err)
	}
	if d.deptRoleRepo.replaceCalls != 0 {
		t.Fatalf("dept-role: repository must not be called, calls=%d", d.deptRoleRepo.replaceCalls)
	}

	dept := uuid.New()
	d = newTestDepsWithMetrics(t, dept)
	_, err = d.svc.ReplaceDeptMappings(context.Background(), uuid.New(), testOwner, []domain.GroupDeptMapping{
		{KeycloakGroupName: "Finance", DepartmentID: dept},
		{KeycloakGroupName: "FINANCE", DepartmentID: dept},
	})
	if code, _ := domain.CodeOf(err); code != domain.ErrCodeInvalidRequest {
		t.Fatalf("dept: expected invalid_request, got %v", err)
	}
	if d.deptRepo.replaceCalls != 0 || d.catalog.calls != 0 {
		t.Fatalf("dept: neither catalog nor repository may be called, catalog=%d repo=%d", d.catalog.calls, d.deptRepo.replaceCalls)
	}
}

// GM-3 and GM-6 propagate a snapshot load failure (cache miss + DB error).
func TestGetters_SnapshotLoadErrorPropagates(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.deptRepo.getErr = errors.New("db unavailable")
	if got, err := d.svc.GetDeptMappings(context.Background(), uuid.New()); err == nil || got != nil {
		t.Fatalf("GetDeptMappings = %v, %v; want nil and the load error", got, err)
	}

	d = newTestDepsWithMetrics(t)
	d.tenantRoleRepo.getErr = errors.New("db unavailable")
	if got, err := d.svc.GetTenantRoleMappings(context.Background(), uuid.New()); err == nil || got != nil {
		t.Fatalf("GetTenantRoleMappings = %v, %v; want nil and the load error", got, err)
	}
}

// A client that went away during the catalog check is a cancellation, not
// a catalog outage: the error is returned as-is, never as 503
// catalog_service_unavailable.
func TestReplaceDeptMappings_CatalogCallCanceledIsNotCatalogOutage(t *testing.T) {
	d := newTestDepsWithMetrics(t)
	d.catalog.unavailable = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := d.svc.ReplaceDeptMappings(ctx, uuid.New(), testOwner, []domain.GroupDeptMapping{{KeycloakGroupName: "g", DepartmentID: uuid.New()}})
	if err == nil || err.Error() != "catalog unavailable" {
		t.Fatalf("expected the catalog client's own error, got %v", err)
	}
	if code, ok := domain.CodeOf(err); ok {
		t.Fatalf("a canceled catalog call must not be classified, got code %q", code)
	}
	if d.deptRepo.replaceCalls != 0 {
		t.Fatalf("repository must not be called, calls=%d", d.deptRepo.replaceCalls)
	}
}

// GM-4 and GM-5 queue for a write slot like GM-2 does: a caller that leaves
// while queued fails with its context error, never reaches the repository,
// and is counted as canceled.
func TestReplace_QueuedWriteCanceled_DeptAndTenantRole(t *testing.T) {
	reg := prometheus.NewRegistry()
	dept := uuid.New()
	d := newTestDepsOn(t, reg, dept)
	d.svc.SetWriteConcurrency(1)
	block, entered := make(chan struct{}), make(chan struct{})
	d.deptRoleRepo.afterReplace = func() { close(entered); <-block }

	done := make(chan error, 1)
	go func() {
		_, err := d.svc.ReplaceDeptRoleMappings(context.Background(), uuid.New(), testOwner, nil)
		done <- err
	}()
	<-entered // the only slot is held

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.svc.ReplaceDeptMappings(ctx, uuid.New(), testOwner, []domain.GroupDeptMapping{{KeycloakGroupName: "g", DepartmentID: dept}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("dept: expected context.Canceled, got %v", err)
	}
	if _, err := d.svc.ReplaceTenantRoleMappings(ctx, uuid.New(), testOwner, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "g", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("tenant-role: expected context.Canceled, got %v", err)
	}
	if d.deptRepo.replaceCalls != 0 {
		t.Fatalf("dept: queued write must not reach the repository, calls=%d", d.deptRepo.replaceCalls)
	}
	if got := writesFor(t, reg, "dept", "canceled"); got != 1 {
		t.Fatalf("writes_total{dept,canceled} = %v, want 1", got)
	}
	if got := writesFor(t, reg, "tenant_role", "canceled"); got != 1 {
		t.Fatalf("writes_total{tenant_role,canceled} = %v, want 1", got)
	}

	close(block)
	if err := <-done; err != nil {
		t.Fatalf("first write: %v", err)
	}
}
