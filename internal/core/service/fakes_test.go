package service_test

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
)

// fakeDeptRoleRepo is an in-memory port.GroupDeptRoleRepository used only
// by unit tests in this package, so the service can be exercised without a
// real database.
type fakeDeptRoleRepo struct {
	byTenant map[uuid.UUID][]domain.GroupDeptRoleMapping

	getErr, replaceErr, resolveErr, deleteErr error
	replaceCalls, getCalls                    int
}

func newFakeDeptRoleRepo() *fakeDeptRoleRepo {
	return &fakeDeptRoleRepo{byTenant: map[uuid.UUID][]domain.GroupDeptRoleMapping{}}
}

func (f *fakeDeptRoleRepo) GetMappings(_ context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error) {
	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}
	return append([]domain.GroupDeptRoleMapping{}, f.byTenant[tenantID]...), nil
}

func (f *fakeDeptRoleRepo) ReplaceMappings(_ context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error) {
	f.replaceCalls++
	if f.replaceErr != nil {
		return nil, f.replaceErr
	}
	stored := make([]domain.GroupDeptRoleMapping, len(desired))
	for i, m := range desired {
		if m.ID == uuid.Nil {
			m.ID = uuid.New()
		}
		m.TenantID = tenantID
		stored[i] = m
	}
	f.byTenant[tenantID] = stored
	return append([]domain.GroupDeptRoleMapping{}, stored...), nil
}

func (f *fakeDeptRoleRepo) ResolveGroups(_ context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptRoleMapping, error) {
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	var out []domain.GroupDeptRoleMapping
	set := map[string]struct{}{}
	for _, g := range groupNames {
		set[g] = struct{}{}
	}
	for _, m := range f.byTenant[tenantID] {
		if _, ok := set[m.KeycloakGroupName]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeDeptRoleRepo) DeleteTenantMappings(_ context.Context, tenantID uuid.UUID) (int64, error) {
	if f.deleteErr != nil {
		return 0, f.deleteErr
	}
	n := int64(len(f.byTenant[tenantID]))
	delete(f.byTenant, tenantID)
	return n, nil
}

// fakeTenantRoleRepo mirrors fakeDeptRoleRepo for group_tenant_role_mappings.
type fakeTenantRoleRepo struct {
	byTenant map[uuid.UUID][]domain.GroupTenantRoleMapping

	getErr, replaceErr, deleteErr error
	replaceCalls, getCalls        int
}

func newFakeTenantRoleRepo() *fakeTenantRoleRepo {
	return &fakeTenantRoleRepo{byTenant: map[uuid.UUID][]domain.GroupTenantRoleMapping{}}
}

func (f *fakeTenantRoleRepo) GetMappings(_ context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error) {
	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}
	return append([]domain.GroupTenantRoleMapping{}, f.byTenant[tenantID]...), nil
}

func (f *fakeTenantRoleRepo) ReplaceMappings(_ context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error) {
	f.replaceCalls++
	if f.replaceErr != nil {
		return nil, f.replaceErr
	}
	stored := make([]domain.GroupTenantRoleMapping, len(desired))
	for i, m := range desired {
		if m.ID == uuid.Nil {
			m.ID = uuid.New()
		}
		m.TenantID = tenantID
		stored[i] = m
	}
	f.byTenant[tenantID] = stored
	return append([]domain.GroupTenantRoleMapping{}, stored...), nil
}

func (f *fakeTenantRoleRepo) ResolveGroups(_ context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupTenantRoleMapping, error) {
	var out []domain.GroupTenantRoleMapping
	set := map[string]struct{}{}
	for _, g := range groupNames {
		set[g] = struct{}{}
	}
	for _, m := range f.byTenant[tenantID] {
		if _, ok := set[m.KeycloakGroupName]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeTenantRoleRepo) DeleteTenantMappings(_ context.Context, tenantID uuid.UUID) (int64, error) {
	if f.deleteErr != nil {
		return 0, f.deleteErr
	}
	n := int64(len(f.byTenant[tenantID]))
	delete(f.byTenant, tenantID)
	return n, nil
}

// fakeDeptRepo mirrors fakeDeptRoleRepo for group_dept_mappings.
type fakeDeptRepo struct {
	byTenant map[uuid.UUID][]domain.GroupDeptMapping

	getErr, replaceErr, deleteErr error
	replaceCalls, getCalls        int
}

func newFakeDeptRepo() *fakeDeptRepo {
	return &fakeDeptRepo{byTenant: map[uuid.UUID][]domain.GroupDeptMapping{}}
}

func (f *fakeDeptRepo) GetMappings(_ context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error) {
	f.getCalls++
	if f.getErr != nil {
		return nil, f.getErr
	}
	return append([]domain.GroupDeptMapping{}, f.byTenant[tenantID]...), nil
}

func (f *fakeDeptRepo) ReplaceMappings(_ context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error) {
	f.replaceCalls++
	if f.replaceErr != nil {
		return nil, f.replaceErr
	}
	stored := make([]domain.GroupDeptMapping, len(desired))
	for i, m := range desired {
		if m.ID == uuid.Nil {
			m.ID = uuid.New()
		}
		m.TenantID = tenantID
		stored[i] = m
	}
	f.byTenant[tenantID] = stored
	return append([]domain.GroupDeptMapping{}, stored...), nil
}

func (f *fakeDeptRepo) ResolveGroups(_ context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptMapping, error) {
	var out []domain.GroupDeptMapping
	set := map[string]struct{}{}
	for _, g := range groupNames {
		set[g] = struct{}{}
	}
	for _, m := range f.byTenant[tenantID] {
		if _, ok := set[m.KeycloakGroupName]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

func (f *fakeDeptRepo) DeleteTenantMappings(_ context.Context, tenantID uuid.UUID) (int64, error) {
	if f.deleteErr != nil {
		return 0, f.deleteErr
	}
	n := int64(len(f.byTenant[tenantID]))
	delete(f.byTenant, tenantID)
	return n, nil
}

// fakeCache is an in-memory port.Cache.
type fakeCache struct {
	departments []domain.DepartmentValidity
	mappings    map[uuid.UUID]domain.GroupResolution

	getMappingsErr, setMappingsErr, invalidateErr error
	setCalls, invalidateCalls, getCalls           int
}

func newFakeCache() *fakeCache {
	return &fakeCache{mappings: map[uuid.UUID]domain.GroupResolution{}}
}

func (f *fakeCache) GetDepartments(_ context.Context) ([]domain.DepartmentValidity, bool, error) {
	if f.departments == nil {
		return nil, false, nil
	}
	return f.departments, true, nil
}

func (f *fakeCache) SetDepartments(_ context.Context, departments []domain.DepartmentValidity) error {
	f.departments = departments
	return nil
}

func (f *fakeCache) GetMappings(_ context.Context, tenantID uuid.UUID) (domain.GroupResolution, bool, error) {
	f.getCalls++
	if f.getMappingsErr != nil {
		return domain.GroupResolution{}, false, f.getMappingsErr
	}
	snapshot, ok := f.mappings[tenantID]
	return snapshot, ok, nil
}

func (f *fakeCache) SetMappings(_ context.Context, tenantID uuid.UUID, snapshot domain.GroupResolution) error {
	f.setCalls++
	if f.setMappingsErr != nil {
		return f.setMappingsErr
	}
	f.mappings[tenantID] = snapshot
	return nil
}

func (f *fakeCache) InvalidateMappings(_ context.Context, tenantID uuid.UUID) error {
	f.invalidateCalls++
	if f.invalidateErr != nil {
		return f.invalidateErr
	}
	delete(f.mappings, tenantID)
	return nil
}

func (f *fakeCache) InvalidateDepartments(_ context.Context) error { return nil }
func (f *fakeCache) GetDepartmentsStale(_ context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *fakeCache) SetDepartmentsStale(_ context.Context, _ []domain.DepartmentValidity) error {
	return nil
}
func (f *fakeCache) Ping(context.Context) error { return nil }

// fakeCatalogClient is an in-memory port.CatalogClient.
type fakeCatalogClient struct {
	activeDepartments map[uuid.UUID]bool
	unavailable       bool
	calls             int
}

func newFakeCatalogClient(active ...uuid.UUID) *fakeCatalogClient {
	set := make(map[uuid.UUID]bool, len(active))
	for _, a := range active {
		set[a] = true
	}
	return &fakeCatalogClient{activeDepartments: set}
}

func (f *fakeCatalogClient) ValidateDepartments(_ context.Context, ids []uuid.UUID) ([]uuid.UUID, error) {
	f.calls++
	if f.unavailable {
		return nil, fmt.Errorf("catalog unavailable")
	}
	var invalid []uuid.UUID
	for _, id := range ids {
		if !f.activeDepartments[id] {
			invalid = append(invalid, id)
		}
	}
	return invalid, nil
}

func (f *fakeCatalogClient) Ping(context.Context) error { return nil }
