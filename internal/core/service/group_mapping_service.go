// Package service implements the core business logic of
// group-mapping-jit-config: the tenant-admin configuration use cases
// (GM-1..GM-6), the internal JIT group-resolution use case (GM-I1), and the
// tenant offboarding cascade. It depends only on internal/core/port and
// internal/core/domain — never on a concrete adapter — so it can be unit
// tested against fakes and is agnostic to Gin, pgx, or Valkey.
package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
)

// GroupMappingService implements port.GroupMappingService.
type GroupMappingService struct {
	deptRoleRepo   port.GroupDeptRoleRepository
	tenantRoleRepo port.GroupTenantRoleRepository
	deptRepo       port.GroupDeptRepository
	cache          port.Cache
	catalog        port.CatalogClient
	metrics        *observability.Metrics
	logger         port.SlogStyleLogger
	tracer         trace.Tracer
}

var _ port.GroupMappingService = (*GroupMappingService)(nil)

// NewGroupMappingService wires a GroupMappingService from its ports. logger
// is the shared gincommon-backed Logger built once in main() (see
// cmd/group-mapping/main.go) — wrapped here so every call site below keeps
// its existing slog-style syntax.
func NewGroupMappingService(
	deptRoleRepo port.GroupDeptRoleRepository,
	tenantRoleRepo port.GroupTenantRoleRepository,
	deptRepo port.GroupDeptRepository,
	cache port.Cache,
	catalog port.CatalogClient,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer trace.Tracer,
) *GroupMappingService {
	return &GroupMappingService{
		deptRoleRepo:   deptRoleRepo,
		tenantRoleRepo: tenantRoleRepo,
		deptRepo:       deptRepo,
		cache:          cache,
		catalog:        catalog,
		metrics:        metrics,
		logger:         port.NewSlogStyleLogger(logger),
		tracer:         tracer,
	}
}

// GetDeptRoleMappings implements GM-1, cache-aside via
// gm:mappings:{tenant}:local (LLD §6.2) — shared with GM-3/GM-6, since the
// cached snapshot always holds all three tables together.
func (s *GroupMappingService) GetDeptRoleMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptRoleMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.GetDeptRoleMappings")
	defer span.End()
	snapshot, err := s.mappingsSnapshot(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return snapshot.DeptRoleMappings, nil
}

// ReplaceDeptRoleMappings implements GM-2: full-replacement reconcile of
// group_dept_role_mappings, no catalog validation involved.
func (s *GroupMappingService) ReplaceDeptRoleMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ReplaceDeptRoleMappings")
	defer span.End()

	for _, m := range desired {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}

	result, err := s.deptRoleRepo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		s.metrics.RecordWrite(ctx, "dept_role", "error")
		return nil, fmt.Errorf("replace dept role mappings: %w", err)
	}
	s.metrics.RecordWrite(ctx, "dept_role", "success")

	s.invalidateMappingsCache(ctx, tenantID)
	return result, nil
}

// GetDeptMappings implements GM-3, cache-aside (see GetDeptRoleMappings).
func (s *GroupMappingService) GetDeptMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupDeptMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.GetDeptMappings")
	defer span.End()
	snapshot, err := s.mappingsSnapshot(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return snapshot.DeptMappings, nil
}

// ReplaceDeptMappings implements GM-4: full-replacement reconcile of
// group_dept_mappings, with every referenced department_id validated
// against the Catalog Service before any write is attempted.
func (s *GroupMappingService) ReplaceDeptMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ReplaceDeptMappings")
	defer span.End()

	for _, m := range desired {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}

	if err := s.validateDepartments(ctx, desired); err != nil {
		return nil, err
	}

	result, err := s.deptRepo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		s.metrics.RecordWrite(ctx, "dept", "error")
		return nil, fmt.Errorf("replace dept mappings: %w", err)
	}
	s.metrics.RecordWrite(ctx, "dept", "success")

	s.invalidateMappingsCache(ctx, tenantID)
	return result, nil
}

func (s *GroupMappingService) validateDepartments(ctx context.Context, desired []domain.GroupDeptMapping) error {
	seen := make(map[uuid.UUID]struct{}, len(desired))
	ids := make([]uuid.UUID, 0, len(desired))
	for _, m := range desired {
		if _, ok := seen[m.DepartmentID]; ok {
			continue
		}
		seen[m.DepartmentID] = struct{}{}
		ids = append(ids, m.DepartmentID)
	}
	if len(ids) == 0 {
		return nil
	}

	invalid, err := s.catalog.ValidateDepartments(ctx, ids)
	if err != nil {
		return domain.ErrCatalogUnavailable
	}
	if len(invalid) > 0 {
		strs := make([]string, len(invalid))
		for i, id := range invalid {
			strs[i] = id.String()
		}
		return domain.NewError(
			domain.ErrCodeDepartmentNotInCatalog,
			fmt.Sprintf("department(s) not found or inactive in catalog: %s", strings.Join(strs, ", ")),
		)
	}
	return nil
}

// GetTenantRoleMappings implements GM-6, cache-aside (see GetDeptRoleMappings).
func (s *GroupMappingService) GetTenantRoleMappings(ctx context.Context, tenantID uuid.UUID) ([]domain.GroupTenantRoleMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.GetTenantRoleMappings")
	defer span.End()
	snapshot, err := s.mappingsSnapshot(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	return snapshot.TenantRoleMappings, nil
}

// ReplaceTenantRoleMappings implements GM-5: full-replacement reconcile of
// group_tenant_role_mappings. role_code == "member" is rejected with
// invalid_role (enforced by domain.GroupTenantRoleMapping.Validate).
func (s *GroupMappingService) ReplaceTenantRoleMappings(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ReplaceTenantRoleMappings")
	defer span.End()

	for _, m := range desired {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}

	result, err := s.tenantRoleRepo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		s.metrics.RecordWrite(ctx, "tenant_role", "error")
		return nil, fmt.Errorf("replace tenant role mappings: %w", err)
	}
	s.metrics.RecordWrite(ctx, "tenant_role", "success")

	s.invalidateMappingsCache(ctx, tenantID)
	return result, nil
}

// mappingsSnapshot backs GM-1/GM-3/GM-6, cache-aside via
// gm:mappings:{tenant}:local (120s TTL, LLD §6/§11.1). GM-I1 deliberately
// does NOT use this cache — see ResolveGroups.
func (s *GroupMappingService) mappingsSnapshot(ctx context.Context, tenantID uuid.UUID) (domain.GroupResolution, error) {
	snapshot, hit, err := s.cache.GetMappings(ctx, tenantID)
	if err != nil {
		s.logger.WarnContext(ctx, "mappings cache read failed, falling back to database", "error", err.Error())
		hit = false
	}
	s.metrics.RecordCacheHit("gm:mappings", hit)
	if hit {
		return snapshot, nil
	}

	snapshot, err = s.loadFullSnapshot(ctx, tenantID)
	if err != nil {
		return domain.GroupResolution{}, fmt.Errorf("load mappings snapshot: %w", err)
	}
	if cacheErr := s.cache.SetMappings(ctx, tenantID, snapshot); cacheErr != nil {
		s.logger.WarnContext(ctx, "mappings cache population failed", "error", cacheErr.Error())
	}
	return snapshot, nil
}

// ResolveGroups implements GM-I1: given a set of Keycloak group names,
// returns every configured mapping across all three tables whose
// keycloak_group_name matches one of them (case-insensitively). It is a
// pure, side-effect-free read across all three tables for every call —
// deliberately NOT cache-aside (LLD §6.2, GM-D3): department validity and
// the mapping tables themselves are re-read live on every resolution,
// never served from gm:mappings:{tenant}:local (that cache backs GM-1/3/6
// admin reads only).
func (s *GroupMappingService) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ResolveGroups")
	defer span.End()

	snapshot, err := s.loadFullSnapshot(ctx, tenantID)
	if err != nil {
		s.metrics.RecordResolutionCall(ctx, "error")
		return domain.GroupResolution{}, fmt.Errorf("load mappings snapshot: %w", err)
	}

	s.metrics.RecordResolutionCall(ctx, "success")
	return filterResolution(snapshot, groupNames), nil
}

// loadFullSnapshot fetches every mapping configured for tenantID across all
// three tables, concurrently.
func (s *GroupMappingService) loadFullSnapshot(ctx context.Context, tenantID uuid.UUID) (domain.GroupResolution, error) {
	var deptRole []domain.GroupDeptRoleMapping
	var tenantRole []domain.GroupTenantRoleMapping
	var dept []domain.GroupDeptMapping

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		var err error
		deptRole, err = s.deptRoleRepo.GetMappings(gctx, tenantID)
		return err
	})
	g.Go(func() error {
		var err error
		tenantRole, err = s.tenantRoleRepo.GetMappings(gctx, tenantID)
		return err
	})
	g.Go(func() error {
		var err error
		dept, err = s.deptRepo.GetMappings(gctx, tenantID)
		return err
	})
	if err := g.Wait(); err != nil {
		return domain.GroupResolution{}, err
	}

	return domain.GroupResolution{DeptMappings: dept, DeptRoleMappings: deptRole, TenantRoleMappings: tenantRole}, nil
}

func (s *GroupMappingService) invalidateMappingsCache(ctx context.Context, tenantID uuid.UUID) {
	if err := s.cache.InvalidateMappings(ctx, tenantID); err != nil {
		s.logger.WarnContext(ctx, "mappings cache invalidation failed", "error", err.Error())
	}
}

// filterResolution returns the subset of snapshot whose KeycloakGroupName
// matches (case-insensitively) one of groupNames.
func filterResolution(snapshot domain.GroupResolution, groupNames []string) domain.GroupResolution {
	wanted := make(map[string]struct{}, len(groupNames))
	for _, g := range groupNames {
		wanted[strings.ToLower(strings.TrimSpace(g))] = struct{}{}
	}

	result := domain.NewGroupResolution()
	for _, m := range snapshot.DeptMappings {
		if _, ok := wanted[strings.ToLower(m.KeycloakGroupName)]; ok {
			result.DeptMappings = append(result.DeptMappings, m)
		}
	}
	for _, m := range snapshot.DeptRoleMappings {
		if _, ok := wanted[strings.ToLower(m.KeycloakGroupName)]; ok {
			result.DeptRoleMappings = append(result.DeptRoleMappings, m)
		}
	}
	for _, m := range snapshot.TenantRoleMappings {
		if _, ok := wanted[strings.ToLower(m.KeycloakGroupName)]; ok {
			result.TenantRoleMappings = append(result.TenantRoleMappings, m)
		}
	}
	return result
}
