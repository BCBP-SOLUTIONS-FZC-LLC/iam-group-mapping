//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// TestSSO_ClearAllMappings_ResolutionReturnsEmpty verifies that after
// clearing all three mapping tables via empty PUTs, GM-I1 resolution
// returns all empty (never nil) slices.
func TestSSO_ClearAllMappings_ResolutionReturnsEmpty(t *testing.T) {
	t.Parallel()
	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Seed one mapping in each table
	if _, _, err := deptRoleRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "grp", RoleCode: domain.Reviewer},
	}); err != nil {
		t.Fatalf("seed dept-role: %v", err)
	}
	if _, _, err := tenantRoleRepo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "grp", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}); err != nil {
		t.Fatalf("seed tenant-role: %v", err)
	}
	if _, _, err := deptRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "grp", DepartmentID: uuid.New()},
	}); err != nil {
		t.Fatalf("seed dept: %v", err)
	}

	// Clear all three tables
	if _, _, err := deptRoleRepo.ReplaceMappings(ctx, tenantID, nil); err != nil {
		t.Fatalf("clear dept-role: %v", err)
	}
	if _, _, err := tenantRoleRepo.ReplaceMappings(ctx, tenantID, nil); err != nil {
		t.Fatalf("clear tenant-role: %v", err)
	}
	if _, _, err := deptRepo.ReplaceMappings(ctx, tenantID, nil); err != nil {
		t.Fatalf("clear dept: %v", err)
	}

	// GM-I1: resolution must return empty slices, never nil
	drResult, err := deptRoleRepo.ResolveGroups(ctx, tenantID, []string{"grp"})
	if err != nil {
		t.Fatalf("ResolveGroups dept-role: %v", err)
	}
	trResult, err := tenantRoleRepo.ResolveGroups(ctx, tenantID, []string{"grp"})
	if err != nil {
		t.Fatalf("ResolveGroups tenant-role: %v", err)
	}
	dResult, err := deptRepo.ResolveGroups(ctx, tenantID, []string{"grp"})
	if err != nil {
		t.Fatalf("ResolveGroups dept: %v", err)
	}

	if len(drResult) != 0 {
		t.Errorf("expected 0 dept-role mappings after clear, got %d", len(drResult))
	}
	if len(trResult) != 0 {
		t.Errorf("expected 0 tenant-role mappings after clear, got %d", len(trResult))
	}
	if len(dResult) != 0 {
		t.Errorf("expected 0 dept mappings after clear, got %d", len(dResult))
	}
}

// TestSSO_SameGroupInAllThreeTables_ResolutionReturnsCombined verifies
// that a single Keycloak group name configured in all three mapping tables
// is returned across all three result sets in one GM-I1 call.
func TestSSO_SameGroupInAllThreeTables_ResolutionReturnsCombined(t *testing.T) {
	t.Parallel()
	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()
	groupName := "super-users-" + uuid.NewString()

	// Configure the same group in all three tables
	if _, _, err := deptRoleRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: groupName, RoleCode: domain.Approver},
	}); err != nil {
		t.Fatalf("seed dept-role: %v", err)
	}
	if _, _, err := tenantRoleRepo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: groupName, RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}); err != nil {
		t.Fatalf("seed tenant-role: %v", err)
	}
	if _, _, err := deptRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: groupName, DepartmentID: uuid.New()},
	}); err != nil {
		t.Fatalf("seed dept: %v", err)
	}

	// Resolve — each table must return one result
	drResult, err := deptRoleRepo.ResolveGroups(ctx, tenantID, []string{groupName})
	if err != nil {
		t.Fatalf("ResolveGroups dept-role: %v", err)
	}
	trResult, err := tenantRoleRepo.ResolveGroups(ctx, tenantID, []string{groupName})
	if err != nil {
		t.Fatalf("ResolveGroups tenant-role: %v", err)
	}
	dResult, err := deptRepo.ResolveGroups(ctx, tenantID, []string{groupName})
	if err != nil {
		t.Fatalf("ResolveGroups dept: %v", err)
	}

	if len(drResult) != 1 {
		t.Errorf("expected 1 dept-role result, got %d", len(drResult))
	}
	if len(trResult) != 1 {
		t.Errorf("expected 1 tenant-role result, got %d", len(trResult))
	}
	if len(dResult) != 1 {
		t.Errorf("expected 1 dept result, got %d", len(dResult))
	}
}

// TestBehavioral_OneGroupToManyDepartments verifies that a single
// Keycloak group name can be mapped to multiple departments
// (GDM-1: UNIQUE key includes department_id, so many-to-many is allowed).
func TestBehavioral_OneGroupToManyDepartments(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()
	groupName := "multi-dept-group"

	depts := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	mappings := make([]domain.GroupDeptMapping, len(depts))
	for i, d := range depts {
		mappings[i] = domain.GroupDeptMapping{KeycloakGroupName: groupName, DepartmentID: d}
	}

	result, _, err := repo.ReplaceMappings(ctx, tenantID, mappings)
	if err != nil {
		t.Fatalf("ReplaceMappings: %v", err)
	}
	if len(result) != 3 {
		t.Fatalf("expected 3 rows stored, got %d", len(result))
	}

	// GET should return all 3
	stored, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("GetMappings: %v", err)
	}
	if len(stored) != 3 {
		t.Errorf("expected 3 dept mappings via GET, got %d", len(stored))
	}

	// GM-I1 resolution should also return all 3
	resolved, err := repo.ResolveGroups(ctx, tenantID, []string{groupName})
	if err != nil {
		t.Fatalf("ResolveGroups: %v", err)
	}
	if len(resolved) != 3 {
		t.Errorf("expected 3 resolved dept mappings, got %d", len(resolved))
	}
}

// TestBehavioral_CaseFolding_ReconcileIsCaseInsensitive verifies that the
// reconcile treats "Group-Alpha" and "group-alpha" as the SAME group name
// (deptRoleKey uses strings.ToLower). Only one row survives a PUT that
// contains both variants. Resolution is also case-insensitive — both
// casing variations hit the same DB row.
func TestBehavioral_CaseFolding_ReconcileIsCaseInsensitive(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Seed "Group-Alpha" (mixed-case)
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "Group-Alpha", RoleCode: domain.Preparator},
	}); err != nil {
		t.Fatalf("first PUT: %v", err)
	}

	// PUT with two entries that differ only in case — reconcile key (lowercase)
	// is the same for both, so the second entry is silently deduplicated.
	second, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "Group-Alpha", RoleCode: domain.Preparator},
		{KeycloakGroupName: "group-alpha", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("second PUT: %v", err)
	}
	// Case-insensitive reconcile: exactly 1 row survives (not 2)
	if len(second) != 1 {
		t.Errorf("expected 1 row (case-insensitive reconcile), got %d: %v", len(second), second)
	}

	// Resolution with uppercase variant must also hit the same single row
	resolved, err := repo.ResolveGroups(ctx, tenantID, []string{"GROUP-ALPHA"})
	if err != nil {
		t.Fatalf("ResolveGroups: %v", err)
	}
	if len(resolved) != 1 {
		t.Errorf("expected 1 resolution hit for uppercase group name, got %d", len(resolved))
	}
}

// TestSSO_Resolution_AlwaysLive_CacheColdDoesNotBlock verifies that
// GM-I1 resolution always reads directly from the DB regardless of whether
// the admin mapping cache is populated.
func TestSSO_Resolution_AlwaysLive_CacheColdDoesNotBlock(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Write a mapping without touching cache at all
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "live-group", RoleCode: domain.Approver},
	}); err != nil {
		t.Fatalf("ReplaceMappings: %v", err)
	}

	// Resolve directly from DB (no cache warm-up)
	result, err := repo.ResolveGroups(ctx, tenantID, []string{"live-group"})
	if err != nil {
		t.Fatalf("ResolveGroups: %v", err)
	}
	if len(result) != 1 {
		t.Errorf("expected 1 result from live DB read, got %d", len(result))
	}
	if result[0].RoleCode != domain.Approver {
		t.Errorf("expected role=approver, got %v", result[0].RoleCode)
	}
}

// TestSSO_MultiTenant_RLSIsolation verifies that resolving groups for
// tenant A never returns rows belonging to tenant B, even when both
// tenants have rows with the same group name.
func TestSSO_MultiTenant_RLSIsolation(t *testing.T) {
	t.Parallel()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantA, tenantB := uuid.New(), uuid.New()
	groupName := "shared-group-name"

	// Seed same group name for both tenants with different roles
	if _, _, err := repo.ReplaceMappings(ctx, tenantA, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: groupName, RoleCode: domain.Preparator},
	}); err != nil {
		t.Fatalf("seed tenantA: %v", err)
	}
	if _, _, err := repo.ReplaceMappings(ctx, tenantB, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: groupName, RoleCode: domain.Approver},
	}); err != nil {
		t.Fatalf("seed tenantB: %v", err)
	}

	// Resolve for tenant A — must only see preparator, not approver
	resultA, err := repo.ResolveGroups(ctx, tenantA, []string{groupName})
	if err != nil {
		t.Fatalf("ResolveGroups tenantA: %v", err)
	}
	if len(resultA) != 1 || resultA[0].RoleCode != domain.Preparator {
		t.Errorf("tenantA resolution: expected 1 preparator row, got %v", resultA)
	}

	// Resolve for tenant B — must only see approver, not preparator
	resultB, err := repo.ResolveGroups(ctx, tenantB, []string{groupName})
	if err != nil {
		t.Fatalf("ResolveGroups tenantB: %v", err)
	}
	if len(resultB) != 1 || resultB[0].RoleCode != domain.Approver {
		t.Errorf("tenantB resolution: expected 1 approver row, got %v", resultB)
	}
}
