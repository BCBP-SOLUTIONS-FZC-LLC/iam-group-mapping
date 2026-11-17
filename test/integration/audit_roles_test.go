//go:build integration

package integration

// Startup and migration guards for the platform-audit outbox's roles
// (rls-reviewer findings): drift on pending_audit_entries' RLS, membership
// between group_mapping_app and group_mapping_audit_drainer, a drainer with
// mapping-table privileges, and the down migration leaving RLS on.
//
// Role membership is cluster-wide, so the tests that grant it are NOT
// parallel: they run before every parallel test is released, and revert.

import (
	"context"
	"errors"
	"os"
	"testing"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

func adminExec(t *testing.T, sql string) {
	t.Helper()
	if err := testutil.Exec(context.Background(), adminDB, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func openDrainerPool(t *testing.T, dsn string) *pgcommon.Pool {
	t.Helper()
	pool, err := pgcommon.NewPool(context.Background(), pgcommon.Config{DSN: dsn, MaxConns: 1, PGBouncerMode: true})
	if err != nil {
		t.Fatalf("drainer pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestVerifyRuntime_OutboxRLSDrift(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]string{
		"extra permissive policy": `CREATE POLICY open_all ON pending_audit_entries USING (true)`,
		"RLS not forced":          `ALTER TABLE pending_audit_entries NO FORCE ROW LEVEL SECURITY`,
		"isolation loosened":      `ALTER POLICY tenant_isolation ON pending_audit_entries USING (true)`,
	} {
		db := newFaultDB(t)
		if err := postgres.VerifyRuntime(context.Background(), db.app); err != nil {
			t.Fatalf("%s: a migrated database must pass first: %v", name, err)
		}
		db.exec(t, fault)
		if err := postgres.VerifyRuntime(context.Background(), db.app); !errors.Is(err, postgres.ErrRLSNotEnforced) {
			t.Fatalf("%s: expected ErrRLSNotEnforced, got %v", name, err)
		}
	}
}

// Not parallel: GRANT ... TO a role is cluster-wide.
func TestVerifyRuntime_AppInDrainerRoleRefused(t *testing.T) {
	adminExec(t, `GRANT group_mapping_audit_drainer TO group_mapping_app`)
	t.Cleanup(func() { adminExec(t, `REVOKE group_mapping_audit_drainer FROM group_mapping_app`) })
	if err := postgres.VerifyRuntime(context.Background(), pgPool); !errors.Is(err, postgres.ErrUnsafeRuntimeRole) {
		t.Fatalf("expected ErrUnsafeRuntimeRole, got %v", err)
	}
	// The migration refuses it too, before touching a fresh database.
	err := postgres.RunMigrations(context.Background(), withDatabase(adminDSN, newEmptyDB(t)), observability.FallbackLogger())
	requireErrContains(t, err, "unrelated to group_mapping_app")
}

func TestVerifyDrainerRuntime(t *testing.T) {
	ctx := context.Background()
	if err := postgres.VerifyDrainerRuntime(ctx, openDrainerPool(t, drainerDSN)); err != nil {
		t.Fatalf("the provisioned drainer role must pass: %v", err)
	}
	if err := postgres.VerifyDrainerRuntime(ctx, pgPool); !errors.Is(err, postgres.ErrUnsafeDrainerRole) {
		t.Fatalf("the app role has mapping-table grants: expected ErrUnsafeDrainerRole, got %v", err)
	}
	if err := postgres.VerifyDrainerRuntime(ctx, adminDB); !errors.Is(err, postgres.ErrUnsafeDrainerRole) {
		t.Fatalf("a superuser: expected ErrUnsafeDrainerRole, got %v", err)
	}
}

// Not parallel: cluster-wide membership.
func TestVerifyDrainerRuntime_DrainerInAppRoleRefused(t *testing.T) {
	adminExec(t, `GRANT group_mapping_app TO group_mapping_audit_drainer`)
	t.Cleanup(func() { adminExec(t, `REVOKE group_mapping_app FROM group_mapping_audit_drainer`) })
	if err := postgres.VerifyDrainerRuntime(context.Background(), openDrainerPool(t, drainerDSN)); !errors.Is(err, postgres.ErrUnsafeDrainerRole) {
		t.Fatalf("expected ErrUnsafeDrainerRole, got %v", err)
	}
	err := postgres.RunMigrations(context.Background(), withDatabase(adminDSN, newEmptyDB(t)), observability.FallbackLogger())
	requireErrContains(t, err, "unrelated to group_mapping_app")
}

func TestVerifyDrainerRuntime_MappingTableGrantRefused(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	db.exec(t, `GRANT SELECT ON group_dept_mappings TO group_mapping_audit_drainer`)
	if err := postgres.VerifyDrainerRuntime(context.Background(), openDrainerPool(t, withDatabase(drainerDSN, db.name))); !errors.Is(err, postgres.ErrUnsafeDrainerRole) {
		t.Fatalf("expected ErrUnsafeDrainerRole, got %v", err)
	}
}

func TestVerifyDrainerRuntime_QueryError(t *testing.T) {
	t.Parallel()
	pool := openDrainerPool(t, drainerDSN)
	pool.Close()
	err := postgres.VerifyDrainerRuntime(context.Background(), pool)
	requireErrContains(t, err, "verify audit drainer role")
}

// The down migration leaves RLS on: a later grant still sees nothing.
func TestAuditOutboxDownMigration_KeepsRLS(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	if err := testutil.Exec(ctx, db.admin, `INSERT INTO pending_audit_entries (tenant_id, idempotency_key, entry) VALUES (gen_random_uuid(), 'k', '{}')`); err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("../../internal/adapter/outbound/postgres/migrations/0002_audit_outbox.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	db.exec(t, string(down))
	db.exec(t, `GRANT SELECT ON pending_audit_entries TO group_mapping_app`)
	var n int
	if err := testutil.QueryRowScan(ctx, db.app, []any{&n}, `SELECT count(*) FROM pending_audit_entries`); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("after the down migration the app role sees %d outbox rows", n)
	}
}
