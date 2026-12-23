// Package service implements the core business logic of
// group-mapping-jit-config: the tenant-admin configuration use cases
// (GM-1..GM-6), the internal JIT group-resolution use case (GM-I1), and the
// tenant offboarding cascade. It depends only on internal/core/port and
// internal/core/domain — never on a concrete adapter — so it can be unit
// tested against fakes and is agnostic to Gin, pgx, or Valkey.
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// GroupMappingService implements port.GroupMappingService.
type GroupMappingService struct {
	deptRoleRepo   port.GroupDeptRoleRepository
	tenantRoleRepo port.GroupTenantRoleRepository
	deptRepo       port.GroupDeptRepository
	resolver       port.GroupResolver
	cache          port.Cache
	catalog        port.CatalogClient
	rolesCatalog   port.RolesCatalogClient // ADR-0009: dynamic role validation
	metrics        *observability.Metrics
	logger         observability.SlogStyleLogger
	tracer         observability.Tracer

	// writeSlots bounds concurrent tenant-admin writes per process. Each
	// write holds a pooled connection for its whole reconcile — and while
	// waiting on the tenant's advisory lock (up to PG_LOCK_TIMEOUT) — so an
	// unbounded stream of PUTs (one tenant_admin, or a stolen admin token)
	// could occupy the entire pool, and GM-I1 (every login, all tenants)
	// would queue behind it. Waiting here holds no connection.
	writeSlots chan struct{}
}

// DefaultWriteConcurrency is the default number of concurrent writes per
// process — well below the pool size (PG_MAX_CONNS, 20 in the chart), so
// GM-I1 always has connections left. See SetWriteConcurrency.
const DefaultWriteConcurrency = 4

var _ port.GroupMappingService = (*GroupMappingService)(nil)

// NewGroupMappingService wires a GroupMappingService from its ports. logger
// is the shared gincommon-backed Logger built once in main() (see
// cmd/group-mapping/main.go) — wrapped here so every call site below keeps
// its existing slog-style syntax.
func NewGroupMappingService(
	deptRoleRepo port.GroupDeptRoleRepository,
	tenantRoleRepo port.GroupTenantRoleRepository,
	deptRepo port.GroupDeptRepository,
	resolver port.GroupResolver,
	cache port.Cache,
	catalog port.CatalogClient,
	rolesCatalog port.RolesCatalogClient,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer observability.Tracer,
) *GroupMappingService {
	return &GroupMappingService{
		deptRoleRepo:   deptRoleRepo,
		tenantRoleRepo: tenantRoleRepo,
		deptRepo:       deptRepo,
		resolver:       resolver,
		cache:          cache,
		catalog:        catalog,
		rolesCatalog:   rolesCatalog,
		metrics:        metrics,
		logger:         observability.NewSlogStyleLogger(logger),
		tracer:         tracer,
		writeSlots:     make(chan struct{}, DefaultWriteConcurrency),
	}
}

// SetWriteConcurrency overrides DefaultWriteConcurrency (WRITE_CONCURRENCY).
// Call before serving; n < 1 is treated as 1.
func (s *GroupMappingService) SetWriteConcurrency(n int) {
	s.writeSlots = make(chan struct{}, max(n, 1))
}

// acquireWrite waits for a write slot without holding a database
// connection. A request whose deadline expires while queued fails with the
// context error (503 request_timeout; 499 if the client left).
func (s *GroupMappingService) acquireWrite(ctx context.Context) (release func(), err error) {
	select {
	case s.writeSlots <- struct{}{}:
		return func() { <-s.writeSlots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for a write slot: %w", ctx.Err())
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
func (s *GroupMappingService) ReplaceDeptRoleMappings(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ReplaceDeptRoleMappings")
	defer span.End()

	for _, m := range desired {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}
	if err := domain.CheckDistinctKeys(desired, domain.DeptRoleKey); err != nil {
		return nil, err
	}

	// writeStart is captured before acquireWrite so the histogram includes
	// write-slot queue time (bounded by the request deadline). This matches
	// the tenant-admin's end-to-end experience of a PUT request.
	writeStart := time.Now()
	release, err := s.acquireWrite(ctx)
	if err != nil {
		s.metrics.RecordWrite(ctx, "dept_role", writeResult(ctx, err))
		return nil, err
	}
	defer release()

	auditCtx := withWriteAudit(ctx, port.AuditEntryDeptRolesChanged, actor, groupNames(desired, func(m domain.GroupDeptRoleMapping) string { return m.KeycloakGroupName }))
	result, summary, err := s.deptRoleRepo.ReplaceMappings(auditCtx, tenantID, desired)
	res := writeResult(ctx, err)
	if err == nil {
		res = "success"
	}
	s.metrics.RecordWriteDuration(ctx, "dept_role", res, time.Since(writeStart).Seconds())
	if err != nil {
		s.metrics.RecordWrite(ctx, "dept_role", res)
		s.afterUncertainWrite(ctx, tenantID, actor, "dept_role", err)
		return nil, fmt.Errorf("replace dept role mappings: %w", err)
	}
	s.metrics.RecordWrite(ctx, "dept_role", "success")
	s.auditWrite(ctx, tenantID, actor, "dept_role", summary)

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
func (s *GroupMappingService) ReplaceDeptMappings(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ReplaceDeptMappings")
	defer span.End()

	for _, m := range desired {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}
	if err := domain.CheckDistinctKeys(desired, domain.DeptKey); err != nil {
		return nil, err
	}

	if err := s.validateDepartments(ctx, desired); err != nil {
		return nil, err
	}

	writeStart := time.Now()
	release, err := s.acquireWrite(ctx)
	if err != nil {
		s.metrics.RecordWrite(ctx, "dept", writeResult(ctx, err))
		return nil, err
	}
	defer release()

	auditCtx := withWriteAudit(ctx, port.AuditEntryDeptsChanged, actor, groupNames(desired, func(m domain.GroupDeptMapping) string { return m.KeycloakGroupName }))
	result, summary, err := s.deptRepo.ReplaceMappings(auditCtx, tenantID, desired)
	res := writeResult(ctx, err)
	if err == nil {
		res = "success"
	}
	s.metrics.RecordWriteDuration(ctx, "dept", res, time.Since(writeStart).Seconds())
	if err != nil {
		s.metrics.RecordWrite(ctx, "dept", res)
		s.afterUncertainWrite(ctx, tenantID, actor, "dept", err)
		return nil, fmt.Errorf("replace dept mappings: %w", err)
	}
	s.metrics.RecordWrite(ctx, "dept", "success")
	s.auditWrite(ctx, tenantID, actor, "dept", summary)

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
		// A client that went away is not a catalog outage.
		if isCanceled(ctx, err) {
			return err
		}
		// Keep the cause (timeout, bad status, decode failure) for the
		// 503 log line; the response body still carries only the code.
		return domain.WithCause(domain.ErrCodeCatalogUnavailable, domain.ErrCatalogUnavailable.Message, err)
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

// lookupOwnerRoleID returns the uuid of the platform-default tenant_owner role
// from the gm:roles cache. Returns uuid.Nil when rolesCatalog is nil (test
// mode); uuid.Nil is then passed to CheckOwnerMappingsUnchanged, which treats
// it as a no-op guard so unit tests are unaffected.
func (s *GroupMappingService) lookupOwnerRoleID(ctx context.Context, tenantID uuid.UUID) (uuid.UUID, error) {
	if s.rolesCatalog == nil {
		return uuid.Nil, nil
	}
	roles, err := s.rolesCatalog.GetRoles(ctx, tenantID)
	if err != nil {
		if isCanceled(ctx, err) {
			return uuid.Nil, err
		}
		return uuid.Nil, domain.WithCause(domain.ErrCodeCatalogUnavailable, domain.ErrCatalogUnavailable.Message, err)
	}
	for _, r := range roles {
		if r.Name == domain.TenantOwnerRoleName {
			return r.ID, nil
		}
	}
	// Owner role not found in catalog — this is a catalog seeding gap.
	// Fail closed: return an error rather than silently allowing the write.
	return uuid.Nil, domain.NewError(domain.ErrCodeCatalogUnavailable,
		"tenant_owner role not found in Catalog roles — ensure platform default roles are seeded")
}

// validateRoles checks each role_id in desired against the Catalog roles API
// (gm:roles cache). It also enriches each mapping's RoleName from the cache
// so the owner-guard check and GM-I1 response carry the correct role name.
// All errors, invalids, and enrichments are logged and traced through
// platform-gincommon — no direct logger or OTel import.
func (s *GroupMappingService) validateRoles(ctx context.Context, tenantID uuid.UUID, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error) {
	if s.rolesCatalog == nil || len(desired) == 0 {
		return desired, nil
	}

	ctx, span := s.tracer.Start(ctx, "GroupMappingService.validateRoles")
	defer span.End()

	ids := make([]uuid.UUID, len(desired))
	for i, m := range desired {
		ids[i] = m.RoleID
	}

	invalid, nonAssignable, err := s.rolesCatalog.ValidateRoles(ctx, tenantID, ids)
	if err != nil {
		if isCanceled(ctx, err) {
			observability.RecordSpanError(ctx, err, "canceled")
			return nil, err
		}
		observability.RecordSpanError(ctx, err, "catalog_unavailable")
		s.logger.WarnContext(ctx, "group mapping: roles catalog unavailable during GM-5 validation",
			observability.LogFieldTenantID, tenantID.String(),
			"error", err.Error(),
		)
		return nil, domain.WithCause(domain.ErrCodeCatalogUnavailable, domain.ErrCatalogUnavailable.Message, err)
	}

	if len(invalid) > 0 {
		strs := make([]string, len(invalid))
		for i, id := range invalid {
			strs[i] = id.String()
		}
		s.logger.InfoContext(ctx, "group mapping: GM-5 rejected unknown or inactive role_id(s)",
			observability.LogFieldTenantID, tenantID.String(),
			"invalid_role_ids", strings.Join(strs, ","),
		)
		return nil, domain.NewError(domain.ErrCodeInvalidRequest,
			fmt.Sprintf("role_id(s) not found or inactive in catalog: %s", strings.Join(strs, ", ")))
	}

	if len(nonAssignable) > 0 {
		s.logger.InfoContext(ctx, "group mapping: GM-5 rejected non-assignable role_id (e.g. member)",
			observability.LogFieldTenantID, tenantID.String(),
			"non_assignable_count", len(nonAssignable),
		)
		return nil, domain.ErrInvalidRole
	}

	// Enrich RoleName from the gm:roles cache for the owner-guard and GM-I1 response.
	// Call GetRoles ONCE to build a local roleID→name map rather than calling
	// RoleNameByID once per desired mapping. RoleNameByID calls GetRoles internally,
	// so N mappings would issue up to N+2 CAT-I3 HTTP requests if the cache write
	// that follows ValidateRoles failed (Valkey outage). One call here is always O(1)
	// network — the gm:roles cache was just populated by ValidateRoles above.
	roles, listErr := s.rolesCatalog.GetRoles(ctx, tenantID)
	nameByID := make(map[uuid.UUID]string, len(roles))
	if listErr != nil {
		s.logger.WarnContext(ctx, "group mapping: role list unavailable for name enrichment — RoleName will be empty",
			observability.LogFieldTenantID, tenantID.String(),
			"error", listErr.Error(),
		)
	} else {
		for _, r := range roles {
			nameByID[r.ID] = r.Name
		}
	}

	enriched := make([]domain.GroupTenantRoleMapping, len(desired))
	for i, m := range desired {
		if name, ok := nameByID[m.RoleID]; ok {
			m.RoleName = name
		}
		enriched[i] = m
	}
	return enriched, nil
}

// ReplaceTenantRoleMappings implements GM-5: full-replacement reconcile of
// group_tenant_role_mappings. The member role ID is rejected with
// invalid_role (enforced by validateRoles via CatalogRole.IsAssignable). A
// caller without tenant_owner must leave the tenant_owner mappings exactly
// as they are (domain.CheckOwnerMappingsUnchanged, run under the reconcile
// lock) — otherwise role_assignment_forbidden.
//
// ADR-0009: role_id (UUID from Catalog) replaces role_code (fixed enum).
// Role existence and assignability are validated against gm:roles cache.
func (s *GroupMappingService) ReplaceTenantRoleMappings(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ReplaceTenantRoleMappings")
	defer span.End()

	for _, m := range desired {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}
	if err := domain.CheckDistinctKeys(desired, domain.TenantRoleKey); err != nil {
		return nil, err
	}

	var err error
	desired, err = s.validateRoles(ctx, tenantID, desired)
	if err != nil {
		return nil, err
	}

	// The owner guard is only needed for non-owner actors. Skip lookupOwnerRoleID
	// entirely when the actor already holds tenant_owner — otherwise an unseeded
	// or temporarily unavailable Catalog would cause a 503 even for a tenant_owner
	// doing a simple PUT that has nothing to do with owner mappings.
	//
	// For non-owners: look up the tenant_owner role UUID from the gm:roles cache
	// BEFORE taking the reconcile lock. CheckOwnerMappingsUnchanged now compares
	// by RoleID (uuid), not by RoleName, because current[] rows fetched from the
	// DB have RoleName="" — the column is not stored. (ADR-0009 security fix.)
	var guards []func([]domain.GroupTenantRoleMapping) error
	if !domain.CanManageOwnerMappings(actor) {
		ownerRoleID, lookupErr := s.lookupOwnerRoleID(ctx, tenantID)
		if lookupErr != nil {
			return nil, lookupErr
		}
		guards = append(guards, func(current []domain.GroupTenantRoleMapping) error {
			return domain.CheckOwnerMappingsUnchanged(current, desired, ownerRoleID)
		})
	}

	writeStart := time.Now()
	release, err := s.acquireWrite(ctx)
	if err != nil {
		s.metrics.RecordWrite(ctx, "tenant_role", writeResult(ctx, err))
		return nil, err
	}
	defer release()

	auditCtx := withWriteAudit(ctx, port.AuditEntryTenantRolesChanged, actor, groupNames(desired, func(m domain.GroupTenantRoleMapping) string { return m.KeycloakGroupName }))
	result, summary, err := s.tenantRoleRepo.ReplaceMappings(auditCtx, tenantID, desired, guards...)
	res := writeResult(ctx, err)
	if err == nil {
		res = "success"
	}
	s.metrics.RecordWriteDuration(ctx, "tenant_role", res, time.Since(writeStart).Seconds())
	if err != nil {
		s.metrics.RecordWrite(ctx, "tenant_role", res)
		s.afterUncertainWrite(ctx, tenantID, actor, "tenant_role", err)
		if code, _ := domain.CodeOf(err); code == domain.ErrCodeRoleAssignmentDenied {
			s.logger.WarnContext(ctx, "group mapping write denied: tenant_owner mappings changed by a non-owner",
				observability.LogFieldTenantID, tenantID.String(), observability.LogFieldUserID, actor.UserID, "mapping_type", "tenant_role")
		}
		return nil, fmt.Errorf("replace tenant role mappings: %w", err)
	}
	s.metrics.RecordWrite(ctx, "tenant_role", "success")
	s.auditWrite(ctx, tenantID, actor, "tenant_role", summary)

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
// keycloak_group_name matches one of them (case-insensitively, by
// domain.GroupKey). It is a pure, side-effect-free read of the mapping
// tables for every call — deliberately NOT cache-aside (LLD §6.2, GM-D3):
// it is never served from gm:mappings:{tenant}:local (that cache backs
// GM-1/3/6 admin reads only).
func (s *GroupMappingService) ResolveGroups(ctx context.Context, tenantID uuid.UUID, groupNames []string) (domain.GroupResolution, error) {
	ctx, span := s.tracer.Start(ctx, "GroupMappingService.ResolveGroups")
	defer span.End()

	names := normalizeGroupNames(groupNames)
	if len(names) == 0 {
		s.metrics.RecordResolutionCall(ctx, "success")
		return domain.NewGroupResolution(), nil
	}

	// One transaction on one connection for all three tables, each
	// filtered in SQL on its (tenant_id, group_key) unique index — this is
	// the login-time hot path.
	resolveStart := time.Now()
	result, err := s.resolver.ResolveGroups(ctx, tenantID, names)
	elapsed := time.Since(resolveStart).Seconds()
	if err != nil {
		outcome := "error"
		if isCanceled(ctx, err) {
			outcome = "canceled"
		}
		s.metrics.RecordResolutionCall(ctx, outcome)
		s.metrics.RecordResolutionDuration(ctx, outcome, elapsed)
		return domain.GroupResolution{}, fmt.Errorf("resolve groups: %w", err)
	}

	s.metrics.RecordResolutionCall(ctx, "success")
	s.metrics.RecordResolutionDuration(ctx, "success", elapsed)
	return result, nil
}

// normalizeGroupNames puts groupNames into the canonical stored form
// (domain.NormalizeGroupName), dropping blanks, exact duplicates, and names
// longer than any stored name can be (they cannot match, and an IdP token
// can carry arbitrarily long ones). Duplicates are judged by
// domain.GroupKey, the same key the repositories match on.
func normalizeGroupNames(groupNames []string) []string {
	seen := make(map[string]struct{}, len(groupNames))
	out := make([]string, 0, len(groupNames))
	for _, g := range groupNames {
		n := domain.NormalizeGroupName(g)
		if n == "" || !domain.GroupNameFits(n) {
			continue
		}
		k := domain.GroupKey(n)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, n)
	}
	return out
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

// writeResult classifies a failed write for iam_group_mapping_writes_total:
// "rejected" for outcomes the caller caused or can retry (validation, 403
// role_assignment_forbidden, 409 mapping_conflict, 422), "error" only for
// server-side failures — so the write-path error-rate SLO pages on 5xx
// alone, not on an admin's rejected PUT — and "canceled" when the client
// went away first, which is neither.
func writeResult(ctx context.Context, err error) string {
	if isCanceled(ctx, err) {
		return "canceled"
	}
	if domain.IsClientError(err) {
		return "rejected"
	}
	return "error"
}

// isCanceled reports whether err is (or was caused by) the caller canceling
// the request — a disconnect, or an upstream caller's own deadline
// canceling its GM-I1 call — rather than a server-side failure.
func isCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
}

// withWriteAudit attaches the write's Audit Log entry (LLD §7.5) to ctx. The
// repository enqueues it into platform-audit's outbox inside the reconcile
// transaction, after the diff is applied, so exactly one entry exists per
// committed PUT reconcile — including one that changed nothing, as before —
// and none for a write that rolled back. Delivery is the outbox runner's:
// Audit Log's availability never affects the write.
//
// Metadata is the desired set's group names (IdP group names, tenant
// configuration — not personal data) and their count; the actor is the
// reconciling user's IdP subject.
func withWriteAudit(ctx context.Context, entryType string, actor domain.Actor, names []string) context.Context {
	return port.WithAuditRecord(ctx, port.AuditRecord{
		EntryType:       entryType,
		Action:          "update",
		SourceEventType: port.AuditSourceEventGroupMappingChanged,
		ActorUserID:     actor.UserID,
		Metadata: map[string]any{
			"group_names":   names,
			"mapping_count": len(names),
		},
	})
}

// groupNames returns the distinct group names of mappings, in request
// order. A GM-4 desired set can map one group to several departments, so
// names are deduplicated (exact spelling: the request has already passed
// CheckDistinctKeys for its own table).
func groupNames[T any](mappings []T, name func(T) string) []string {
	seen := make(map[string]struct{}, len(mappings))
	names := make([]string, 0, len(mappings))
	for _, m := range mappings {
		n := name(m)
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		names = append(names, n)
	}
	return names
}

// auditWrite records who changed which tenant's mappings and by how much —
// the per-write audit record LLD §7.5 requires. Group names are
// deliberately not logged (tenant configuration data); the counts plus the
// actor and tenant are enough to correlate with the tenant's GET history.
func (s *GroupMappingService) auditWrite(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, mappingType string, summary domain.ReconcileSummary) {
	s.logger.InfoContext(ctx, "group mappings replaced",
		"audit", true,
		observability.LogFieldTenantID, tenantID.String(),
		observability.LogFieldUserID, actor.UserID,
		"mapping_type", mappingType,
		"inserted", summary.Inserted,
		"updated", summary.Updated,
		"deleted", summary.Deleted,
	)
}

// afterUncertainWrite handles a write that failed with a cancellation or
// timeout. Such an error can arrive after the server already applied the
// COMMIT (the client disconnected, or the deadline fired, while COMMIT was
// in flight), so the outcome is unknown: fence the cache anyway (idempotent
// and cheap — a spurious fence costs one uncached read) and write an audit
// record marked outcome_unknown, so a committed change never goes
// unaudited.
func (s *GroupMappingService) afterUncertainWrite(ctx context.Context, tenantID uuid.UUID, actor domain.Actor, mappingType string, err error) {
	// Only a context cancellation/deadline leaves the outcome unknown. A
	// statement_timeout (57014, also request_timeout) is a server-side
	// cancel of a statement inside the transaction: certainly rolled back.
	if !isCanceled(ctx, err) && !errors.Is(err, context.DeadlineExceeded) {
		return
	}
	s.invalidateMappingsCache(ctx, tenantID)
	s.logger.WarnContext(context.WithoutCancel(ctx), "group mappings write outcome unknown (canceled or timed out, possibly after commit)",
		"audit", true,
		"outcome_unknown", true,
		observability.LogFieldTenantID, tenantID.String(),
		observability.LogFieldUserID, actor.UserID,
		"mapping_type", mappingType,
		"error", err.Error(),
	)
}

// invalidationTimeout bounds each post-commit invalidation attempt.
const invalidationTimeout = time.Second

// invalidateMappingsCache fences gm:mappings:{tenant}:local after a
// committed write. It runs on a context detached from the request's
// cancellation: the write has already committed, so a client disconnect or
// the request deadline firing now must not skip the fence — go-redis fails
// fast on a done context, and a skipped fence serves the old snapshot to
// GM-1/3/6 for up to the 120s TTL. One retry absorbs a transient Valkey
// blip; a final failure is counted as well as logged.
func (s *GroupMappingService) invalidateMappingsCache(ctx context.Context, tenantID uuid.UUID) {
	invalidateMappings(ctx, s.cache, s.metrics, s.logger, tenantID)
}

// invalidateMappings is the shared post-commit fence (writes and the
// offboarding cascade): detached from request/message cancellation, one
// retry, and a counted, logged final failure.
func invalidateMappings(ctx context.Context, cache port.Cache, metrics *observability.Metrics, logger observability.SlogStyleLogger, tenantID uuid.UUID) {
	detached := context.WithoutCancel(ctx)
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		attemptCtx, cancel := context.WithTimeout(detached, invalidationTimeout)
		err = cache.InvalidateMappings(attemptCtx, tenantID)
		cancel()
		if err == nil {
			return
		}
	}
	metrics.RecordCacheInvalidationFailure()
	logger.WarnContext(detached, "mappings cache invalidation failed; admin reads may be stale until the cache TTL expires",
		observability.LogFieldTenantID, tenantID.String(), "error", err.Error())
}
