package service_test

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// fakeDeptRoleRepo is an in-memory port.GroupDeptRoleRepository used only
// by unit tests in this package, so the service can be exercised without a
// real database.
type fakeDeptRoleRepo struct {
	// auditRecords are the AuditRecords ReplaceMappings received on ctx.
	auditRecords []port.AuditRecord
	byTenant     map[uuid.UUID][]domain.GroupDeptRoleMapping

	getErr, replaceErr, resolveErr, deleteErr error
	replaceCalls, getCalls, resolveCalls      int
	// afterReplace, if set, runs after a successful ReplaceMappings (e.g. to
	// cancel the caller's context right after the "commit").
	afterReplace func()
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

func (f *fakeDeptRoleRepo) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, domain.ReconcileSummary, error) {
	f.replaceCalls++
	if rec, ok := port.AuditRecordFromContext(ctx); ok {
		f.auditRecords = append(f.auditRecords, rec)
	}
	if f.replaceErr != nil {
		return nil, domain.ReconcileSummary{}, f.replaceErr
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
	if f.afterReplace != nil {
		f.afterReplace()
	}
	return append([]domain.GroupDeptRoleMapping{}, stored...), domain.ReconcileSummary{Inserted: len(stored)}, nil
}

func (f *fakeDeptRoleRepo) ResolveGroups(_ context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptRoleMapping, error) {
	f.resolveCalls++
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	var out []domain.GroupDeptRoleMapping
	set := map[string]struct{}{}
	for _, g := range groupNames {
		set[domain.GroupKey(g)] = struct{}{} // repositories match on group_key
	}
	for _, m := range f.byTenant[tenantID] {
		if _, ok := set[domain.GroupKey(m.KeycloakGroupName)]; ok {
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
	// auditRecords are the AuditRecords ReplaceMappings received on ctx.
	auditRecords []port.AuditRecord
	byTenant     map[uuid.UUID][]domain.GroupTenantRoleMapping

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

func (f *fakeTenantRoleRepo) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping, guards ...func([]domain.GroupTenantRoleMapping) error) ([]domain.GroupTenantRoleMapping, domain.ReconcileSummary, error) {
	f.replaceCalls++
	if rec, ok := port.AuditRecordFromContext(ctx); ok {
		f.auditRecords = append(f.auditRecords, rec)
	}
	for _, guard := range guards {
		if err := guard(f.byTenant[tenantID]); err != nil {
			return nil, domain.ReconcileSummary{}, err
		}
	}
	if f.replaceErr != nil {
		return nil, domain.ReconcileSummary{}, f.replaceErr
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
	return append([]domain.GroupTenantRoleMapping{}, stored...), domain.ReconcileSummary{Inserted: len(stored)}, nil
}

func (f *fakeTenantRoleRepo) ResolveGroups(_ context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupTenantRoleMapping, error) {
	var out []domain.GroupTenantRoleMapping
	set := map[string]struct{}{}
	for _, g := range groupNames {
		set[domain.GroupKey(g)] = struct{}{} // repositories match on group_key
	}
	for _, m := range f.byTenant[tenantID] {
		if _, ok := set[domain.GroupKey(m.KeycloakGroupName)]; ok {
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
	// auditRecords are the AuditRecords ReplaceMappings received on ctx.
	auditRecords []port.AuditRecord
	byTenant     map[uuid.UUID][]domain.GroupDeptMapping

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

func (f *fakeDeptRepo) ReplaceMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, domain.ReconcileSummary, error) {
	f.replaceCalls++
	if rec, ok := port.AuditRecordFromContext(ctx); ok {
		f.auditRecords = append(f.auditRecords, rec)
	}
	if f.replaceErr != nil {
		return nil, domain.ReconcileSummary{}, f.replaceErr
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
	return append([]domain.GroupDeptMapping{}, stored...), domain.ReconcileSummary{Inserted: len(stored)}, nil
}

func (f *fakeDeptRepo) ResolveGroups(_ context.Context, tenantID uuid.UUID, groupNames []string) ([]domain.GroupDeptMapping, error) {
	var out []domain.GroupDeptMapping
	set := map[string]struct{}{}
	for _, g := range groupNames {
		set[domain.GroupKey(g)] = struct{}{} // repositories match on group_key
	}
	for _, m := range f.byTenant[tenantID] {
		if _, ok := set[domain.GroupKey(m.KeycloakGroupName)]; ok {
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
	// invalidateCtxErrs records ctx.Err() as seen by each InvalidateMappings.
	invalidateCtxErrs []error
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

func (f *fakeCache) InvalidateMappings(ctx context.Context, tenantID uuid.UUID) error {
	f.invalidateCalls++
	f.invalidateCtxErrs = append(f.invalidateCtxErrs, ctx.Err())
	if f.invalidateErr != nil {
		return f.invalidateErr
	}
	delete(f.mappings, tenantID)
	return nil
}

func (f *fakeCache) InvalidateDepartments(context.Context) error { return nil }

// GetRoles, SetRoles, InvalidateRoles — ADR-0009 stubs for unit tests.
// Role validation in tests is bypassed by setting a nil RolesCatalogClient
// (service.validateRoles no-ops when rolesCatalog == nil).
func (f *fakeCache) GetRoles(_ context.Context, _ uuid.UUID) ([]domain.CatalogRole, bool, error) {
	return nil, false, nil
}
func (f *fakeCache) SetRoles(_ context.Context, _ uuid.UUID, _ []domain.CatalogRole) error {
	return nil
}
func (f *fakeCache) InvalidateRoles(_ context.Context, _ uuid.UUID) error { return nil }

func (f *fakeCache) Ping(context.Context) error { return nil }

// fakeRolesCatalogClient is an in-memory port.RolesCatalogClient.
// By default it accepts any role UUID (all roles valid and assignable).
type fakeRolesCatalogClient struct {
	roles       map[uuid.UUID]domain.CatalogRole
	unavailable bool
}

func newFakeRolesCatalogClient(roles ...domain.CatalogRole) *fakeRolesCatalogClient {
	m := make(map[uuid.UUID]domain.CatalogRole, len(roles))
	for _, r := range roles {
		m[r.ID] = r
	}
	return &fakeRolesCatalogClient{roles: m}
}

func (f *fakeRolesCatalogClient) GetRoles(_ context.Context, _ uuid.UUID) ([]domain.CatalogRole, error) {
	if f.unavailable {
		return nil, fmt.Errorf("roles catalog unavailable")
	}
	out := make([]domain.CatalogRole, 0, len(f.roles))
	for _, r := range f.roles {
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeRolesCatalogClient) ValidateRoles(_ context.Context, _ uuid.UUID, ids []uuid.UUID) (invalid, nonAssignable []uuid.UUID, err error) {
	if f.unavailable {
		return nil, nil, fmt.Errorf("roles catalog unavailable")
	}
	if len(f.roles) == 0 {
		// no roles configured — accept everything (bypass validation in tests)
		return nil, nil, nil
	}
	for _, id := range ids {
		r, found := f.roles[id]
		if !found || !r.IsActive {
			invalid = append(invalid, id)
			continue
		}
		if !r.IsAssignable() {
			nonAssignable = append(nonAssignable, id)
		}
	}
	return invalid, nonAssignable, nil
}

func (f *fakeRolesCatalogClient) RoleNameByID(_ context.Context, _, roleID uuid.UUID) (string, error) {
	if r, ok := f.roles[roleID]; ok {
		return r.Name, nil
	}
	return "", nil
}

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

// testOwner is the Actor used where a test exercises the reconcile itself,
// not the role-assignment rules: a tenant_owner may change every mapping.
var testOwner = domain.Actor{UserID: "test-owner", Roles: []string{"tenant_owner"}}

// fakeResolver implements port.GroupResolver over the three fake
// repositories, the way GroupResolutionRepository runs the same three
// lookups in one transaction.
type fakeResolver struct {
	deptRole   *fakeDeptRoleRepo
	tenantRole *fakeTenantRoleRepo
	dept       *fakeDeptRepo
}

func (f fakeResolver) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error) {
	result := domain.NewGroupResolution()
	deptRole, err := f.deptRole.ResolveGroups(ctx, tenantID, groupNames)
	if err != nil {
		return domain.GroupResolution{}, err
	}
	tenantRole, err := f.tenantRole.ResolveGroups(ctx, tenantID, groupNames)
	if err != nil {
		return domain.GroupResolution{}, err
	}
	dept, err := f.dept.ResolveGroups(ctx, tenantID, groupNames)
	if err != nil {
		return domain.GroupResolution{}, err
	}
	result.DeptRoleMappings = append(result.DeptRoleMappings, deptRole...)
	result.TenantRoleMappings = append(result.TenantRoleMappings, tenantRole...)
	result.DeptMappings = append(result.DeptMappings, dept...)
	return result, nil
}
