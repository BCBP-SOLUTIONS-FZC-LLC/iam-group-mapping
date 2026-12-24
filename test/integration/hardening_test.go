//go:build integration

package integration

// hardening_test.go covers the production-readiness fixes that only a real
// Postgres/Valkey can prove: serialized concurrent reconciles, the
// case-insensitive unique indexes (0001_init), unique violations
// and lock timeouts surfacing as mapping_conflict, per-transaction timeouts, and the cache
// invalidation fence.

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// TestReplaceMappings_ConcurrentFirstWritesSerialize guards the fix for
// SELECT ... FOR UPDATE locking nothing on an empty tenant: N concurrent
// full-replacement PUTs must all succeed, and the final state must be
// exactly ONE caller's desired state, never a merge.
func TestReplaceMappings_ConcurrentFirstWritesSerialize(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	const writers = 8
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
				{KeycloakGroupName: "shared", RoleCode: domain.Reviewer},
				{KeycloakGroupName: fmt.Sprintf("writer-%d", i), RoleCode: domain.Approver},
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d failed: %v", i, err)
		}
	}

	final, err := repo.GetMappings(ctx, tenantID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(final) != 2 {
		t.Fatalf("expected exactly one writer's 2-row desired state, got %d rows (merged states): %+v", len(final), final)
	}
}

// TestUniqueIndex_CaseVariantsRejected proves the case-insensitive unique
// indexes in 0001_init: the database
// itself refuses a case-variant duplicate, even bypassing the HTTP layer's
// duplicate check.
func TestUniqueIndex_CaseVariantsRejected(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	for _, stmt := range []string{
		`INSERT INTO group_dept_role_mappings (tenant_id, keycloak_group_name, group_key, role_code) VALUES ('%[1]s', 'Admins', 'admins', 'reviewer'), ('%[1]s', 'admins', 'admins', 'approver')`,
		`INSERT INTO group_tenant_role_mappings (tenant_id, keycloak_group_name, group_key, role_id) VALUES ('%[1]s', 'Admins', 'admins', '00000001-0000-0000-0000-000000000003'), ('%[1]s', 'ADMINS', 'admins', '00000001-0000-0000-0000-000000000002')`,
		`INSERT INTO group_dept_mappings (tenant_id, keycloak_group_name, group_key, department_id) VALUES ('%[1]s', 'Admins', 'admins', '%[2]s'), ('%[1]s', 'admins', 'admins', '%[2]s')`,
	} {
		err := testutil.Exec(ctx, adminDB, fmt.Sprintf(stmt, tenantID, uuid.New()))
		if !pgcommon.IsUniqueViolation(err) {
			t.Fatalf("expected unique_violation for %q, got %v", stmt, err)
		}
	}
}

// TestReplaceMappings_ReconcileWithCaseVariantDesiredIsSingleRow verifies a
// repository-level desired state with case variants (which the HTTP layer
// normally rejects first) yields a mapping_conflict, never two rows.
func TestReplaceMappings_ReconcileWithCaseVariantDesiredIsSingleRow(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool)
	ctx := context.Background()
	tenantID := uuid.New()

	_, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "Admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
		{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
	})
	if code, _ := domain.CodeOf(err); code != domain.ErrCodeConflict {
		t.Fatalf("expected mapping_conflict, got %v", err)
	}
	rows, getErr := repo.GetMappings(ctx, tenantID)
	if getErr != nil || len(rows) != 0 {
		t.Fatalf("expected the failed transaction to leave no rows, got %d (err=%v)", len(rows), getErr)
	}
}

// TestTxTimeouts_LockTimeoutApplied verifies the per-transaction
// lock_timeout (pgcommon.Config.LockTimeout, applied by pgcommon's RunInTx
// with SET LOCAL semantics) bounds a PUT stuck behind another writer's reconcile lock, and
// that the timeout surfaces as mapping_conflict rather than a 500.
func TestTxTimeouts_LockTimeoutApplied(t *testing.T) {
	ctx := context.Background()
	// pgcommon applies the pool's lock_timeout to every transaction.
	shortLockPool, err := pgcommon.NewPool(ctx, pgcommon.Config{
		DSN:              appDSN,
		GUCProvider:      pgcommon.GUCSetFromContext,
		PGBouncerMode:    true,
		StatementTimeout: 5 * time.Second,
		LockTimeout:      200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer shortLockPool.Close()

	tenantID := uuid.New()
	locked, release := make(chan struct{}), make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- pgcommon.RunInTx(ctx, adminDB, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
			if _, lockErr := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "group_dept_role_mappings:"+tenantID.String()); lockErr != nil {
				return lockErr
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked

	start := time.Now()
	_, _, err = postgres.NewGroupDeptRoleRepository(shortLockPool).ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: "g", RoleCode: domain.Reviewer}})
	close(release)
	if holderErr := <-holderDone; holderErr != nil {
		t.Fatalf("lock holder: %v", holderErr)
	}

	if code, _ := domain.CodeOf(err); code != domain.ErrCodeConflict {
		t.Fatalf("expected mapping_conflict from lock_timeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("expected lock_timeout to bound the wait (~200ms per attempt), took %s", elapsed)
	}
}

// TestCache_InvalidationFenceBlocksStaleWriteBack reproduces the stale
// write-back race: a reader that loaded its snapshot before a write, and
// populates the cache only after that write's invalidation, must not
// re-poison the cache.
func TestCache_InvalidationFenceBlocksStaleWriteBack(t *testing.T) {
	cache := valkey.NewCache(redisC)
	ctx := context.Background()
	tenantID := uuid.New()

	stale := domain.GroupResolution{DeptRoleMappings: []domain.GroupDeptRoleMapping{{KeycloakGroupName: "old", RoleCode: domain.Reviewer}}}

	if err := cache.InvalidateMappings(ctx, tenantID); err != nil { // writer commits, then invalidates
		t.Fatalf("invalidate: %v", err)
	}
	if err := cache.SetMappings(ctx, tenantID, stale); err != nil { // slow reader populates afterwards
		t.Fatalf("set: %v", err)
	}
	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || hit {
		t.Fatalf("expected the stale snapshot to be fenced out (miss), got hit=%v err=%v", hit, err)
	}
}

// TestReplaceMappings_CaseOnlyRenamePersists verifies a PUT that changes
// only the spelling of a retained group name updates it (and bumps nothing
// else), rather than returning 200 while keeping the old spelling.
func TestReplaceMappings_CaseOnlyRenamePersists(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()

	roleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	if _, _, err := roleRepo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "Owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, summary, err := roleRepo.ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}})
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if len(got) != 1 || got[0].KeycloakGroupName != "owners" || summary.Updated != 1 || summary.Inserted != 0 || summary.Deleted != 0 {
		t.Fatalf("expected one row renamed in place, got %+v summary=%+v", got, summary)
	}

	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	deptID := uuid.New()
	if _, _, seedErr := deptRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{{KeycloakGroupName: "Finance", DepartmentID: deptID}}); seedErr != nil {
		t.Fatalf("seed dept: %v", seedErr)
	}
	gotDept, _, err := deptRepo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{{KeycloakGroupName: "FINANCE", DepartmentID: deptID}})
	if err != nil || len(gotDept) != 1 || gotDept[0].KeycloakGroupName != "FINANCE" {
		t.Fatalf("expected dept mapping renamed in place, got %+v err=%v", gotDept, err)
	}
}
