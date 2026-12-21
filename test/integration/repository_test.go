//go:build integration

package integration

import (
	"context"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/inbox"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// withRevokedPrivilege revokes privilege (e.g. "SELECT", "DELETE") on table
// from the runtime app role for the duration of fn, then restores it —
// using adminDB (BYPASSRLS-capable) so the revoke/grant itself isn't
// subject to RLS. This is how the "wrap a real driver error" branches in
// the postgres package are exercised deterministically and safely: a
// genuine "permission denied for table" error from Postgres, scoped
// tightly to one test and always restored before it returns.
func withRevokedPrivilege(t *testing.T, table, privilege string, fn func()) {
	t.Helper()
	ctx := context.Background()
	if err := testutil.Exec(ctx, adminDB, "REVOKE "+privilege+" ON "+table+" FROM group_mapping_app"); err != nil {
		t.Fatalf("revoke %s on %s: %v", privilege, table, err)
	}
	defer func() {
		if err := testutil.Exec(ctx, adminDB, "GRANT "+privilege+" ON "+table+" TO group_mapping_app"); err != nil {
			t.Fatalf("restore %s on %s: %v", privilege, table, err)
		}
	}()
	fn()
}

func TestGroupDeptRoleRepository_FullReplacementReconcile(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Seed A, B, C. GDRM-1: at most one role per group, no department
	// component on this table at all (LLD §4.2.1).
	seeded, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "A", RoleCode: domain.Preparator},
		{KeycloakGroupName: "B", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "C", RoleCode: domain.Approver},
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	if len(seeded) != 3 {
		t.Fatalf("expected 3 seeded rows, got %d", len(seeded))
	}
	idsByGroup := map[string]uuid.UUID{}
	for _, m := range seeded {
		idsByGroup[m.KeycloakGroupName] = m.ID
	}

	// Reconcile to A, C, D: retain A, retain C, insert D, delete B.
	result, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "A", RoleCode: domain.Preparator},
		{KeycloakGroupName: "C", RoleCode: domain.Approver},
		{KeycloakGroupName: "D", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	groups := make([]string, len(result))
	for i, m := range result {
		groups[i] = m.KeycloakGroupName
	}
	sort.Strings(groups)
	if len(groups) != 3 || groups[0] != "A" || groups[1] != "C" || groups[2] != "D" {
		t.Fatalf("expected exactly [A C D], got %v", groups)
	}

	for _, m := range result {
		switch m.KeycloakGroupName {
		case "A":
			if m.ID != idsByGroup["A"] {
				t.Fatalf("expected A to be retained with its original id, got a new row")
			}
		case "C":
			if m.ID != idsByGroup["C"] {
				t.Fatalf("expected C to be retained with its original id, got a new row")
			}
		}
	}
}

// TestGroupDeptRoleRepository_ReplaceMappings_UpdatesRoleCodeForRetainedGroup
// guards against a real bug this reconcile logic once had: Reconcile keys
// entries by keycloak_group_name only, so a group present in both the
// current and desired sets with a *different* role_code was classified
// "retained" and silently left untouched — the caller's role change was
// dropped with no error, and even the returned/re-selected row still
// showed the old role_code. GM-2's own §5.4 P15-2 documents "insert or
// update" as the intended semantics; this test asserts the update half.
func TestGroupDeptRoleRepository_ReplaceMappings_UpdatesRoleCodeForRetainedGroup(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	seeded, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "senior-engineers", RoleCode: domain.Reviewer},
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	originalID := seeded[0].ID

	result, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "senior-engineers", RoleCode: domain.Approver},
	})
	if err != nil {
		t.Fatalf("reconcile with changed role_code: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected exactly 1 row, got %d", len(result))
	}
	if result[0].ID != originalID {
		t.Fatalf("expected the same row to be retained (id %s), got a new row (id %s) — should update in place, not delete+insert", originalID, result[0].ID)
	}
	if result[0].RoleCode != domain.Approver {
		t.Fatalf("expected role_code to be updated to %q, got %q — the role change was silently dropped", domain.Approver, result[0].RoleCode)
	}

	// Re-read independently of the write's own return value, to rule out
	// a bug where the in-memory result is patched but the row itself
	// wasn't actually written.
	reread, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get after reconcile: %v", err)
	}
	if len(reread) != 1 || reread[0].RoleCode != domain.Approver {
		t.Fatalf("expected a persisted role_code of %q, got %+v", domain.Approver, reread)
	}
}

func TestGroupDeptRoleRepository_ReplaceMappings_IsIdempotent(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	desired := []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
	}

	first, _, err := repo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		t.Fatalf("first replace: %v", err)
	}

	second, _, err := repo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}

	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("expected 1 row both times, got %d and %d", len(first), len(second))
	}
	if first[0].ID != second[0].ID {
		t.Fatalf("expected the same row identity across idempotent PUTs, got %s then %s", first[0].ID, second[0].ID)
	}
	if first[0].RecordVersion != second[0].RecordVersion {
		t.Fatalf("expected record_version unchanged for a retained row (no spurious write), got %d then %d", first[0].RecordVersion, second[0].RecordVersion)
	}
	if !first[0].UpdatedAt.Equal(second[0].UpdatedAt) {
		t.Fatalf("expected updated_at unchanged for a retained row, got %v then %v", first[0].UpdatedAt, second[0].UpdatedAt)
	}
}

func TestGroupDeptRoleRepository_ResolveGroups_CaseInsensitive(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "Senior-Engineers", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "junior-engineers", RoleCode: domain.Preparator},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	result, err := repo.ResolveGroups(ctx, tenantID, []string{"senior-engineers"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(result) != 1 || result[0].KeycloakGroupName != "Senior-Engineers" {
		t.Fatalf("expected case-insensitive match for senior-engineers, got %+v", result)
	}
}

func TestGroupDeptRoleRepository_DeleteTenantMappings(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "a", RoleCode: domain.Preparator},
		{KeycloakGroupName: "b", RoleCode: domain.Reviewer},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	deleted, err := repo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 rows deleted, got %d", deleted)
	}

	remaining, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get after delete: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 rows remaining, got %d", len(remaining))
	}

	// Idempotent: deleting again removes nothing and does not error.
	deletedAgain, err := repo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if deletedAgain != 0 {
		t.Fatalf("expected 0 rows on second delete, got %d", deletedAgain)
	}
}

func TestGroupDeptRoleRepository_GetMappings_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_role_mappings", "SELECT", func() {
		if _, err := repo.GetMappings(context.Background(), uuid.New()); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRoleRepository_ResolveGroups_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_role_mappings", "SELECT", func() {
		if _, err := repo.ResolveGroups(context.Background(), uuid.New(), []string{"anyone"}); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRoleRepository_ReplaceMappings_LockQuery_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_role_mappings", "SELECT", func() {
		if _, _, err := repo.ReplaceMappings(context.Background(), uuid.New(), []domain.GroupDeptRoleMapping{
			{KeycloakGroupName: "x", RoleCode: domain.Reviewer},
		}); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRoleRepository_DeleteTenantMappings_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_role_mappings", "DELETE", func() {
		if _, err := repo.DeleteTenantMappings(context.Background(), uuid.New()); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRoleRepository_ReplaceMappings_InternalDelete_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Exec() (unlike Query()) executes synchronously, so a genuine
	// permission-denied error surfaces immediately from the reconcile's
	// internal DELETE — unlike the lock/reselect SELECTs, whose errors
	// pgx v5 always defers to rows.Err() on the first Next() call instead
	// of returning them from Query() itself.
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "will-be-deleted", RoleCode: domain.Reviewer},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	withRevokedPrivilege(t, "group_dept_role_mappings", "DELETE", func() {
		_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
			{KeycloakGroupName: "replacement", RoleCode: domain.Reviewer},
		})
		if err == nil {
			t.Fatal("expected a permission-denied error from the internal DELETE")
		}
	})
}

func TestGroupDeptRoleRepository_ReplaceMappings_DuplicateNaturalKeyInDesired_ReturnsError(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Two entries in the SAME request body sharing the natural key
	// (keycloak_group_name alone, GDRM-1): Reconcile diffs desired against
	// current, not against itself, so both are queued for insert and the
	// second INSERT collides with UNIQUE(tenant_id, keycloak_group_name) —
	// a real, reachable error path for a malformed request body.
	_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "dup", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "dup", RoleCode: domain.Reviewer},
	})
	if err == nil {
		t.Fatal("expected a unique-constraint error for duplicate natural keys in the same request")
	}
}

func TestGroupTenantRoleRepository_FullReplacementReconcile(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "tender-admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	result, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(result) != 1 || result[0].KeycloakGroupName != "owners" {
		t.Fatalf("expected only owners to remain, got %+v", result)
	}
}

// TestGroupTenantRoleRepository_ReplaceMappings_UpdatesRoleCodeForRetainedGroup
// is the GM-5 counterpart of the same reconcile bug guarded against on
// group_dept_role_mappings — see that test's comment for the full
// explanation. tenantRoleKey is also keycloak_group_name-only (GTRM-1), so
// the same silent-drop failure mode applies here.
func TestGroupTenantRoleRepository_ReplaceMappings_UpdatesRoleCodeForRetainedGroup(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	seeded, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "leadership", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	originalID := seeded[0].ID

	result, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "leadership", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
	})
	if err != nil {
		t.Fatalf("reconcile with changed role_id: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected exactly 1 row, got %d", len(result))
	}
	if result[0].ID != originalID {
		t.Fatalf("expected the same row to be retained (id %s), got a new row (id %s) — should update in place, not delete+insert", originalID, result[0].ID)
	}
	if result[0].RoleID != uuid.MustParse("00000001-0000-0000-0000-000000000001") {
		t.Fatalf("expected role_id to be updated to tenant_owner, got %q — the role change was silently dropped", result[0].RoleID)
	}

	reread, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get after reconcile: %v", err)
	}
	if len(reread) != 1 || reread[0].RoleID != uuid.MustParse("00000001-0000-0000-0000-000000000001") {
		t.Fatalf("expected a persisted role_id of tenant_owner, got %+v", reread)
	}
}

func TestGroupTenantRoleRepository_ResolveGroups_CaseInsensitive(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "Owners-Group", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
		{KeycloakGroupName: "admins-group", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	result, err := repo.ResolveGroups(ctx, tenantID, []string{"owners-group"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(result) != 1 || result[0].KeycloakGroupName != "Owners-Group" {
		t.Fatalf("expected case-insensitive match for owners-group, got %+v", result)
	}
}

func TestGroupTenantRoleRepository_DeleteTenantMappings(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "a", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		{KeycloakGroupName: "b", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	deleted, err := repo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 rows deleted, got %d", deleted)
	}

	remaining, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get after delete: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 rows remaining, got %d", len(remaining))
	}

	deletedAgain, err := repo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if deletedAgain != 0 {
		t.Fatalf("expected 0 rows on second delete, got %d", deletedAgain)
	}
}

func TestGroupTenantRoleRepository_ReplaceMappings_DuplicateNaturalKeyInDesired_ReturnsError(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	// Two entries in the SAME request body sharing the natural key
	// (keycloak_group_name alone, GTRM-1 — at most one role per group, just
	// like GDRM-1): Reconcile diffs desired against current, not against
	// itself, so both are queued for insert and the second INSERT collides
	// with UNIQUE(tenant_id, keycloak_group_name) — a real, reachable error
	// path for a malformed request body.
	_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "dup", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		{KeycloakGroupName: "dup", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	})
	if err == nil {
		t.Fatal("expected a unique-constraint error for duplicate natural keys in the same request")
	}
}

func TestGroupTenantRoleRepository_GetMappings_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_tenant_role_mappings", "SELECT", func() {
		if _, err := repo.GetMappings(context.Background(), uuid.New()); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupTenantRoleRepository_ResolveGroups_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_tenant_role_mappings", "SELECT", func() {
		if _, err := repo.ResolveGroups(context.Background(), uuid.New(), []string{"anyone"}); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupTenantRoleRepository_ReplaceMappings_LockQuery_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_tenant_role_mappings", "SELECT", func() {
		if _, _, err := repo.ReplaceMappings(context.Background(), uuid.New(), []domain.GroupTenantRoleMapping{
			{KeycloakGroupName: "x", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		}); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupTenantRoleRepository_DeleteTenantMappings_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	withRevokedPrivilege(t, "group_tenant_role_mappings", "DELETE", func() {
		if _, err := repo.DeleteTenantMappings(context.Background(), uuid.New()); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupTenantRoleRepository_ReplaceMappings_InternalDelete_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "will-be-deleted", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	withRevokedPrivilege(t, "group_tenant_role_mappings", "DELETE", func() {
		_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
			{KeycloakGroupName: "replacement", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		})
		if err == nil {
			t.Fatal("expected a permission-denied error from the internal DELETE")
		}
	})
}

func TestGroupDeptRepository_FullReplacementReconcile(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()
	financeID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	result, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(result) != 1 || result[0].DepartmentID != financeID {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestGroupDeptRepository_ReplaceMappings_IsIdempotent(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	desired := []domain.GroupDeptMapping{{KeycloakGroupName: "finance-team", DepartmentID: uuid.New()}}

	first, _, err := repo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		t.Fatalf("first replace: %v", err)
	}
	second, _, err := repo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		t.Fatalf("second replace: %v", err)
	}
	if len(first) != 1 || len(second) != 1 || first[0].ID != second[0].ID {
		t.Fatalf("expected the same row identity across idempotent PUTs, got %+v then %+v", first, second)
	}
}

func TestGroupDeptRepository_ReplaceMappings_ReconcileDeletesStaleRows(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()
	financeID, engineeringID := uuid.New(), uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "finance-team", DepartmentID: financeID},
		{KeycloakGroupName: "eng-team", DepartmentID: engineeringID},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	result, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "eng-team", DepartmentID: engineeringID},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(result) != 1 || result[0].KeycloakGroupName != "eng-team" {
		t.Fatalf("expected finance-team to be deleted, got %+v", result)
	}
}

func TestGroupDeptRepository_ResolveGroups_CaseInsensitive(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "Finance-Team", DepartmentID: uuid.New()},
		{KeycloakGroupName: "eng-team", DepartmentID: uuid.New()},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	result, err := repo.ResolveGroups(ctx, tenantID, []string{"finance-team"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(result) != 1 || result[0].KeycloakGroupName != "Finance-Team" {
		t.Fatalf("expected case-insensitive match for finance-team, got %+v", result)
	}
}

func TestGroupDeptRepository_DeleteTenantMappings(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "a", DepartmentID: uuid.New()},
		{KeycloakGroupName: "b", DepartmentID: uuid.New()},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	deleted, err := repo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected 2 rows deleted, got %d", deleted)
	}

	remaining, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get after delete: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("expected 0 rows remaining, got %d", len(remaining))
	}

	deletedAgain, err := repo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("second delete: %v", err)
	}
	if deletedAgain != 0 {
		t.Fatalf("expected 0 rows on second delete, got %d", deletedAgain)
	}
}

func TestGroupDeptRepository_ReplaceMappings_DuplicateNaturalKeyInDesired_ReturnsError(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()
	financeID := uuid.New()

	_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "dup", DepartmentID: financeID},
		{KeycloakGroupName: "dup", DepartmentID: financeID},
	})
	if err == nil {
		t.Fatal("expected a unique-constraint error for duplicate natural keys in the same request")
	}
}

func TestGroupDeptRepository_GetMappings_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_mappings", "SELECT", func() {
		if _, err := repo.GetMappings(context.Background(), uuid.New()); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRepository_ResolveGroups_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_mappings", "SELECT", func() {
		if _, err := repo.ResolveGroups(context.Background(), uuid.New(), []string{"anyone"}); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRepository_ReplaceMappings_LockQuery_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_mappings", "SELECT", func() {
		if _, _, err := repo.ReplaceMappings(context.Background(), uuid.New(), []domain.GroupDeptMapping{
			{KeycloakGroupName: "x", DepartmentID: uuid.New()},
		}); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRepository_DeleteTenantMappings_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	withRevokedPrivilege(t, "group_dept_mappings", "DELETE", func() {
		if _, err := repo.DeleteTenantMappings(context.Background(), uuid.New()); err == nil {
			t.Fatal("expected a permission-denied error")
		}
	})
}

func TestGroupDeptRepository_ReplaceMappings_InternalDelete_PermissionDeniedError(t *testing.T) {
	repo := postgres.NewGroupDeptRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "will-be-deleted", DepartmentID: uuid.New()},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	withRevokedPrivilege(t, "group_dept_mappings", "DELETE", func() {
		_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
			{KeycloakGroupName: "replacement", DepartmentID: uuid.New()},
		})
		if err == nil {
			t.Fatal("expected a permission-denied error from the internal DELETE")
		}
	})
}

// TestInboxStore_AsAppRole exercises platform-events' inbox ledger (the
// processed_events dedup store this service's consumer uses) on the real
// RLS-restricted app-role pool — proving 0001_init's grants on the
// inbox-owned table — including retention pruning.
func TestInboxStore_AsAppRole(t *testing.T) {
	ctx := context.Background()
	store, err := inbox.NewStore(pgPool, "offboarding_consumer")
	if err != nil {
		t.Fatal(err)
	}
	other, err := inbox.NewStore(pgPool, "another_consumer")
	if err != nil {
		t.Fatal(err)
	}
	eventID := uuid.New()

	if seen, isErr := store.IsProcessed(ctx, eventID); isErr != nil || seen {
		t.Fatalf("new event: seen=%v err=%v", seen, isErr)
	}
	for i := range 2 { // marking twice is a no-op
		if markErr := store.MarkProcessed(ctx, eventID); markErr != nil {
			t.Fatalf("mark %d: %v", i+1, markErr)
		}
	}
	if seen, _ := store.IsProcessed(ctx, eventID); !seen {
		t.Fatal("expected the event to be recorded")
	}
	if seen, _ := other.IsProcessed(ctx, eventID); seen {
		t.Fatal("consumers must dedup independently")
	}

	// Retention: age the row past 8 days (as the superuser), prune as the app role.
	if execErr := testutil.Exec(ctx, adminDB, `UPDATE processed_events SET processed_at = now() - interval '9 days' WHERE event_id = $1`, eventID); execErr != nil {
		t.Fatal(execErr)
	}
	deleted, err := store.Prune(ctx, 8*24*time.Hour, 0)
	if err != nil || deleted < 1 {
		t.Fatalf("prune: deleted=%d err=%v", deleted, err)
	}
	if seen, _ := store.IsProcessed(ctx, eventID); seen {
		t.Fatal("expected the expired record pruned")
	}
}
