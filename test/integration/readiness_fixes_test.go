//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// TestClosedPool_MapsToDBUnavailable: after shutdown's DrainAndClose, a
// late request must answer 503 db_unavailable, not 500 — pgcommon's own
// closed-pool sentinel is recognized.
func TestClosedPool_MapsToDBUnavailable(t *testing.T) {
	ctx := context.Background()
	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: appDSN, GUCProvider: pgcommon.GUCSetFromContext, PGBouncerMode: true})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if drainErr := pool.DrainAndClose(ctx); drainErr != nil {
		t.Fatalf("drain: %v", drainErr)
	}
	_, err = postgres.NewGroupDeptRoleRepository(pool).GetMappings(ctx, uuid.New())
	if code, ok := domain.CodeOf(err); !ok || code != domain.ErrCodeDBUnavailable {
		t.Fatalf("expected db_unavailable on a closed pool, got %v", err)
	}
}

// TestNonASCIICaseFolding_ResolvesAcrossCase: GM-I1 matches a stored
// "Äpfel" when the IdP presents "äpfel" — folding is done by
// domain.GroupKey, independent of the database's LC_CTYPE.
func TestNonASCIICaseFolding_ResolvesAcrossCase(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: "Äpfel", RoleCode: domain.Approver}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	res, err := postgres.NewGroupResolutionRepository(pgPool).ResolveGroups(ctx, tenantID, []string{"äpfel"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(res.DeptRoleMappings) != 1 || res.DeptRoleMappings[0].KeycloakGroupName != "Äpfel" {
		t.Fatalf("expected the stored Äpfel mapping, got %+v", res.DeptRoleMappings)
	}
	if res.TenantRoleMappings == nil || res.DeptMappings == nil {
		t.Fatal("resolution slices must never be nil")
	}
}

// TestMigration_RefusesBypassRLSAppRole runs on its own container because
// it alters the cluster-wide role: a pre-existing group_mapping_app with
// BYPASSRLS would void every policy, so the migration must refuse it.
func TestMigration_RefusesBypassRLSAppRole(t *testing.T) {
	ctx := context.Background()
	pg, teardown, err := testutil.StartPostgres(ctx)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	defer teardown()

	admin, err := testutil.NewPool(ctx, pg.AdminDSN)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	defer admin.Close()

	var canLogin, bypass bool
	if scanErr := testutil.QueryRowScan(ctx, admin, []any{&canLogin, &bypass}, `SELECT rolcanlogin, rolbypassrls FROM pg_roles WHERE rolname = 'group_mapping_app'`); scanErr != nil {
		t.Fatalf("read role: %v", scanErr)
	}
	if bypass {
		t.Fatal("group_mapping_app must be created NOBYPASSRLS")
	}

	// CREATE DATABASE cannot run inside a transaction block, so these go
	// through pgcommon's Pool.WithConn (a pooled connection, no transaction)
	// rather than testutil.Exec's RunInTx.
	adminPool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: pg.AdminDSN, MaxConns: 1, MinConns: 1})
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}
	defer adminPool.Close()
	conn := connExecer{adminPool}
	for _, stmt := range []string{`CREATE DATABASE fresh`, `ALTER ROLE group_mapping_app BYPASSRLS`} {
		if _, execErr := conn.Exec(ctx, stmt); execErr != nil {
			t.Fatalf("%s: %v", stmt, execErr)
		}
	}
	freshAdmin := strings.Replace(pg.AdminDSN, "/group_mapping?", "/fresh?", 1)
	err = postgres.RunMigrations(ctx, freshAdmin)
	if !errors.Is(err, postgres.ErrUnsafeAppRole) {
		t.Fatalf("expected the migration to refuse a BYPASSRLS app role, got %v", err)
	}

	// The refusal happens before the runner marks anything dirty: once the
	// DBA fixes the role, a plain re-run succeeds — and a second is a no-op.
	if _, execErr := conn.Exec(ctx, `ALTER ROLE group_mapping_app NOBYPASSRLS`); execErr != nil {
		t.Fatalf("fix role: %v", execErr)
	}
	for i := range 2 {
		if runErr := postgres.RunMigrations(ctx, freshAdmin); runErr != nil {
			t.Fatalf("migration run %d after fixing the role: %v", i+1, runErr)
		}
	}

	// VerifyRuntime against the fresh database, as the app role.
	freshApp := strings.Replace(pg.AppDSN, "/group_mapping?", "/fresh?", 1)
	appPool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: freshApp, PGBouncerMode: true})
	if err != nil {
		t.Fatalf("app pool: %v", err)
	}
	defer appPool.Close()
	freshPool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: freshAdmin, MaxConns: 1, MinConns: 1})
	if err != nil {
		t.Fatalf("connect fresh: %v", err)
	}
	defer freshPool.Close()
	freshConn := connExecer{freshPool}
	exec := func(stmt string) {
		t.Helper()
		if _, execErr := freshConn.Exec(ctx, stmt); execErr != nil {
			t.Fatalf("%s: %v", stmt, execErr)
		}
	}
	if verifyErr := postgres.VerifyRuntime(ctx, appPool); verifyErr != nil {
		t.Fatalf("fresh database should verify: %v", verifyErr)
	}

	// A schema named after the role shadows current_schema() but not the
	// tables' resolution — must still verify.
	exec(`CREATE SCHEMA group_mapping_app`)
	if verifyErr := postgres.VerifyRuntime(ctx, appPool); verifyErr != nil {
		t.Fatalf("a $user schema must not break verification: %v", verifyErr)
	}

	for name, tc := range map[string]struct {
		breakSQL, fixSQL string
		want             error
	}{
		"rls not forced":    {`ALTER TABLE group_dept_mappings NO FORCE ROW LEVEL SECURITY`, `ALTER TABLE group_dept_mappings FORCE ROW LEVEL SECURITY`, postgres.ErrRLSNotEnforced},
		"policy dropped":    {`ALTER POLICY tenant_isolation ON group_dept_mappings RENAME TO other`, `ALTER POLICY other ON group_dept_mappings RENAME TO tenant_isolation`, postgres.ErrRLSNotEnforced},
		"extra permissive":  {`CREATE POLICY dbg ON group_dept_mappings USING (true)`, `DROP POLICY dbg ON group_dept_mappings`, postgres.ErrRLSNotEnforced},
		"policy loosened":   {`ALTER POLICY tenant_isolation ON group_dept_mappings USING (true)`, `ALTER POLICY tenant_isolation ON group_dept_mappings USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)`, postgres.ErrRLSNotEnforced},
		"app owns a table":  {`ALTER TABLE group_dept_mappings OWNER TO group_mapping_app`, `ALTER TABLE group_dept_mappings OWNER TO group_mapping`, postgres.ErrUnsafeRuntimeRole},
		"bypassrls member":  {`CREATE ROLE rls_bypasser NOLOGIN BYPASSRLS; GRANT rls_bypasser TO group_mapping_app`, `REVOKE rls_bypasser FROM group_mapping_app; DROP ROLE rls_bypasser`, postgres.ErrUnsafeRuntimeRole},
		"group_key missing": {`ALTER TABLE group_tenant_role_mappings RENAME COLUMN group_key TO old_key`, `ALTER TABLE group_tenant_role_mappings RENAME COLUMN old_key TO group_key`, postgres.ErrSchemaOutOfDate},
		// ADR-0009: role_id column required after migration 0003. A binary
		// booting against a database without it must be refused at startup.
		"role_id missing": {`ALTER TABLE group_tenant_role_mappings RENAME COLUMN role_id TO old_role_id`, `ALTER TABLE group_tenant_role_mappings RENAME COLUMN old_role_id TO role_id`, postgres.ErrSchemaOutOfDate},
		"table missing":   {`ALTER TABLE group_dept_role_mappings RENAME TO gdrm_old`, `ALTER TABLE gdrm_old RENAME TO group_dept_role_mappings`, postgres.ErrSchemaOutOfDate},
	} {
		exec(tc.breakSQL)
		if verifyErr := postgres.VerifyRuntime(ctx, appPool); !errors.Is(verifyErr, tc.want) {
			t.Errorf("%s: expected %v, got %v", name, tc.want, verifyErr)
		}
		exec(tc.fixSQL)
	}
	if verifyErr := postgres.VerifyRuntime(ctx, appPool); verifyErr != nil {
		t.Fatalf("after restoring everything: %v", verifyErr)
	}
	// A restrictive policy (AND'd) can only narrow access — allowed.
	exec(`CREATE POLICY extra_guard ON group_dept_mappings AS RESTRICTIVE USING (true)`)
	if verifyErr := postgres.VerifyRuntime(ctx, appPool); verifyErr != nil {
		t.Fatalf("a restrictive policy must not fail verification: %v", verifyErr)
	}
}

// TestVerifyRuntime: the RLS-bound app role passes; a superuser (to which
// RLS does not apply) is refused at startup.
func TestVerifyRuntime(t *testing.T) {
	ctx := context.Background()
	if err := postgres.VerifyRuntime(ctx, pgPool); err != nil {
		t.Fatalf("app role should pass: %v", err)
	}
	if err := postgres.VerifyRuntime(ctx, adminDB); !errors.Is(err, postgres.ErrUnsafeRuntimeRole) {
		t.Fatalf("expected ErrUnsafeRuntimeRole for a superuser, got %v", err)
	}
}

// TestReplace_ResyncsStaleGroupKey: a row whose stored group_key no longer
// matches domain.GroupKey (e.g. after a Unicode-table change) is rewritten
// by the next PUT carrying the same desired state, so GM-I1 matches it again.
func TestReplace_ResyncsStaleGroupKey(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	repo := postgres.NewGroupDeptRoleRepository(pgPool)
	desired := []domain.GroupDeptRoleMapping{{KeycloakGroupName: "Ops", RoleCode: domain.Reviewer}}
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, desired); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := testutil.Exec(ctx, adminDB, `UPDATE group_dept_role_mappings SET group_key = 'stale' WHERE tenant_id = $1`, tenantID); err != nil {
		t.Fatalf("corrupt key: %v", err)
	}
	_, summary, err := repo.ReplaceMappings(ctx, tenantID, desired)
	if err != nil {
		t.Fatalf("resync: %v", err)
	}
	if summary.Updated != 1 {
		t.Fatalf("expected the stale row rewritten, summary=%+v", summary)
	}
	res, err := postgres.NewGroupResolutionRepository(pgPool).ResolveGroups(ctx, tenantID, []string{"ops"})
	if err != nil || len(res.DeptRoleMappings) != 1 {
		t.Fatalf("expected ops to resolve after resync, got %+v err=%v", res.DeptRoleMappings, err)
	}
}

// connExecer runs one statement on a pooled connection outside any
// transaction (pgcommon.Pool.WithConn), for DDL like CREATE DATABASE.
type connExecer struct{ pool *pgcommon.Pool }

func (c connExecer) Exec(ctx context.Context, sql string) (struct{}, error) {
	return struct{}{}, c.pool.WithConn(ctx, func(ctx context.Context, conn *pgcommon.Conn) error {
		_, err := conn.Exec(ctx, sql)
		return err
	})
}
