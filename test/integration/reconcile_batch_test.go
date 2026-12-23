//go:build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// specialNames exercise array-literal encoding under PgBouncer mode's
// simple protocol: quotes, commas, braces, backslashes, a literal NULL,
// apostrophes, surrounding-space-free unicode.
var specialNames = []string{`a"b`, `c,d`, `{e}`, `f\g`, `NULL`, `nil`, `o'k`, `x\"y`, `😀 team`}

// TestReplace_MultiRowMixedBatch: one PUT with several inserts, role
// changes, case-only renames, retained rows and deletes — so a misaligned
// unnest() array (ids vs names/keys/roles) cannot go unnoticed — and with
// names that stress the simple-protocol array encoding.
func TestReplace_MultiRowMixedBatch(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)

	seed := []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "keep", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "promote-a", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "promote-b", RoleCode: domain.Preparator},
		{KeycloakGroupName: "Recase-A", RoleCode: domain.Approver},
		{KeycloakGroupName: "Recase-B", RoleCode: domain.Approver},
		{KeycloakGroupName: "drop-a", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "drop-b", RoleCode: domain.Reviewer},
	}
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	desired := []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "keep", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "promote-a", RoleCode: domain.Approver},
		{KeycloakGroupName: "promote-b", RoleCode: domain.Reviewer},
		{KeycloakGroupName: "recase-a", RoleCode: domain.Approver},
		{KeycloakGroupName: "RECASE-B", RoleCode: domain.Preparator},
	}
	for _, n := range specialNames {
		desired = append(desired, domain.GroupDeptRoleMapping{KeycloakGroupName: n, RoleCode: domain.Preparator})
	}
	got, summary, err := repo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		t.Fatalf("mixed reconcile: %v", err)
	}
	if summary.Inserted != len(specialNames) || summary.Updated != 4 || summary.Deleted != 2 {
		t.Fatalf("summary = %+v, want inserted=%d updated=4 deleted=2", summary, len(specialNames))
	}

	want := map[string]domain.DeptRole{}
	for _, d := range desired {
		want[d.KeycloakGroupName] = d.RoleCode
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want %d: %+v", len(got), len(want), got)
	}
	for _, m := range got {
		role, ok := want[m.KeycloakGroupName]
		if !ok || role != m.RoleCode {
			t.Errorf("row %q/%s not in desired state (want %q)", m.KeycloakGroupName, m.RoleCode, role)
		}
	}

	// Every special name resolves back unchanged through the single-tx
	// resolver (also simple protocol).
	res, err := postgres.NewGroupResolutionRepository(pgPool).ResolveGroups(ctx, tenantID, specialNames)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	var names []string
	for _, m := range res.DeptRoleMappings {
		names = append(names, m.KeycloakGroupName)
	}
	sort.Strings(names)
	exp := append([]string(nil), specialNames...)
	sort.Strings(exp)
	if len(names) != len(exp) {
		t.Fatalf("resolved %v, want %v", names, exp)
	}
	for i := range exp {
		if names[i] != exp[i] {
			t.Fatalf("resolved %v, want %v", names, exp)
		}
	}

	// Same batch shape on the other two tables.
	trRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	if _, _, seedErr := trRepo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "Admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		{KeycloakGroupName: "tenders", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
		{KeycloakGroupName: "gone", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	}); seedErr != nil {
		t.Fatalf("seed tenant roles: %v", seedErr)
	}
	_, trSummary, err := trRepo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
		{KeycloakGroupName: "tenders", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
		{KeycloakGroupName: `c,d`, RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	})
	if err != nil || trSummary != (domain.ReconcileSummary{Inserted: 1, Updated: 2, Deleted: 1}) {
		t.Fatalf("tenant-role batch: summary=%+v err=%v", trSummary, err)
	}
	dRepo := postgres.NewGroupDeptRepository(pgPool)
	d1, d2 := uuid.New(), uuid.New()
	if _, _, seedErr := dRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "Eng", DepartmentID: d1}, {KeycloakGroupName: "Eng", DepartmentID: d2}, {KeycloakGroupName: "old", DepartmentID: d1},
	}); seedErr != nil {
		t.Fatalf("seed depts: %v", seedErr)
	}
	_, dSummary, err := dRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{KeycloakGroupName: "eng", DepartmentID: d1}, {KeycloakGroupName: "ENG", DepartmentID: d2}, {KeycloakGroupName: `{e}`, DepartmentID: d2},
	})
	if err != nil || dSummary != (domain.ReconcileSummary{Inserted: 1, Updated: 2, Deleted: 1}) {
		t.Fatalf("dept batch: summary=%+v err=%v", dSummary, err)
	}
}

// TestReplaceTenantRoles_ConcurrentAdminAndOwner: a tenant_admin trying to
// demote the owner mapping and a tenant_owner changing it race on real
// Postgres; the owner guard runs under the reconcile lock, so the admin's
// write is refused whichever commits first, and the owner's always wins.
func TestReplaceTenantRoles_ConcurrentAdminAndOwner(t *testing.T) {
	ctx := context.Background()
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"departments":[],"as_of":"2026-01-01T00:00:00Z"}`))
	}))
	defer catalogSrv.Close()
	svc := newTestService(t, catalogSrv)
	owner := domain.Actor{UserID: "owner", Roles: []string{"tenant_owner"}}
	admin := domain.Actor{UserID: "admin", Roles: []string{"tenant_admin"}}

	for i := range 10 {
		tenantID := uuid.New()
		if _, err := svc.ReplaceTenantRoleMappings(ctx, tenantID, owner, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		var wg sync.WaitGroup
		var adminErr, ownerErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, adminErr = svc.ReplaceTenantRoleMappings(ctx, tenantID, admin, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}})
		}()
		go func() {
			defer wg.Done()
			_, ownerErr = svc.ReplaceTenantRoleMappings(ctx, tenantID, owner, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}, {KeycloakGroupName: "Deputies", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}})
		}()
		wg.Wait()
		if code, _ := domain.CodeOf(adminErr); code != domain.ErrCodeRoleAssignmentDenied {
			t.Fatalf("iteration %d: admin demotion must be refused, got %v", i, adminErr)
		}
		if ownerErr != nil {
			t.Fatalf("iteration %d: owner write failed: %v", i, ownerErr)
		}
		got, err := svc.GetTenantRoleMappings(ctx, tenantID)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		for _, m := range got {
			// RoleName is not stored in DB (ADR-0009); compare by RoleID.
			if m.RoleID != uuid.MustParse("00000001-0000-0000-0000-000000000001") {
				t.Fatalf("iteration %d: a non-owner changed an owner mapping: %+v", i, got)
			}
		}
	}
}

// TestReplace_FoldCollisionRepairs: two stored rows whose names now fold to
// the same key (a Unicode-table change; simulated with a stale stored key)
// are repaired by the next PUT — the extra is deleted and the survivor's
// key rewritten — instead of 409-ing on the unique index forever.
func TestReplace_FoldCollisionRepairs(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	if err := testutil.Exec(ctx, adminDB, `
		INSERT INTO group_dept_role_mappings (tenant_id, keycloak_group_name, group_key, role_code, created_at)
		VALUES ($1, 'Ops', 'ops', 'reviewer', now() - interval '1 minute'),
		       ($1, 'OPS', 'stale-fold', 'approver', now())`, tenantID); err != nil {
		t.Fatalf("seed colliding rows: %v", err)
	}
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	got, summary, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: "Ops", RoleCode: domain.Approver}})
	if err != nil {
		t.Fatalf("repair PUT: %v", err)
	}
	if summary.Deleted != 1 || len(got) != 1 || got[0].RoleCode != domain.Approver {
		t.Fatalf("expected the duplicate deleted and one approver row left, got summary=%+v rows=%+v", summary, got)
	}
}
