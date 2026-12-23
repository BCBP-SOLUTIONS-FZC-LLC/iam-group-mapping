//go:build integration

package integration

// db_fault_test.go drives the postgres adapter's database error branches
// against a real Postgres: row scans that fail, statements the runtime role
// may not run, a lock wait cut short by the request deadline, and catalog
// queries VerifyRuntime / RunMigrations cannot complete. Every fault that
// alters schema, privileges or catalogs is injected into a database of its
// own (newFaultDB), created on the shared container and dropped afterwards,
// so the shared group_mapping database every other test uses is never
// touched and these tests can run in parallel with the rest of the suite.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// faultDB is a migrated database private to one test.
type faultDB struct {
	name     string
	adminDSN string
	appDSN   string
	admin    *pgcommon.Pool // superuser, for fault injection
	app      *pgcommon.Pool // group_mapping_app, configured like production
}

// withDatabase points a DSN from the shared fixture at database name.
func withDatabase(dsn, name string) string {
	return strings.Replace(dsn, "/group_mapping?", "/"+name+"?", 1)
}

// newEmptyDB creates an unmigrated database on the shared container and
// drops it when the test ends.
func newEmptyDB(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	name := "fault_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if _, err := (connExecer{adminDB}).Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database %s: %v", name, err)
	}
	t.Cleanup(func() {
		if _, err := (connExecer{adminDB}).Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	return name
}

// newFaultDB creates a database, migrates it (with a logger, so the
// runner's logging wiring runs too) and opens an admin and an app pool on
// it.
func newFaultDB(t *testing.T) *faultDB {
	t.Helper()
	ctx := context.Background()
	name := newEmptyDB(t)
	db := &faultDB{name: name, adminDSN: withDatabase(adminDSN, name), appDSN: withDatabase(appDSN, name)}
	if err := postgres.RunMigrations(ctx, db.adminDSN, observability.FallbackLogger()); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	admin, err := testutil.NewPool(ctx, db.adminDSN)
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}
	t.Cleanup(admin.Close)
	db.admin = admin
	db.app = openAppPool(t, db.appDSN)
	return db
}

// openAppPool opens a pool configured like main_test.go's pgPool.
func openAppPool(t *testing.T, dsn string) *pgcommon.Pool {
	t.Helper()
	pool, err := pgcommon.NewPool(context.Background(), pgcommon.Config{
		DSN:              dsn,
		GUCProvider:      pgcommon.GUCSetFromContext,
		PGBouncerMode:    true,
		StatementTimeout: 5 * time.Second,
		LockTimeout:      3 * time.Second,
	})
	if err != nil {
		t.Fatalf("app pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func (db *faultDB) exec(t *testing.T, sql string) {
	t.Helper()
	if err := testutil.Exec(context.Background(), db.admin, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// repoTarget adapts one mapping repository to a common shape so each fault
// runs against all three tables.
type repoTarget struct {
	table     string
	cols      string // every column except group_key
	updateMsg string // the wrapping of the retained-row UPDATE's error
	replace   func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, name string) error
	get       func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) (int, error)
	del       func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) error
}

var faultDepartmentID = uuid.MustParse("6f1b8f1e-6a8e-4c39-9d43-3c1f2b7b9a01")

var repoTargets = []repoTarget{
	{
		table:     "group_dept_role_mappings",
		cols:      "id, tenant_id, keycloak_group_name, role_code, record_version, created_at, updated_at",
		updateMsg: "update group_dept_role_mappings",
		replace: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, name string) error {
			_, _, err := postgres.NewGroupDeptRoleRepository(pool).ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: name, RoleCode: domain.Reviewer}})
			return err
		},
		get: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) (int, error) {
			rows, err := postgres.NewGroupDeptRoleRepository(pool).GetMappings(ctx, tenantID)
			return len(rows), err
		},
		del: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) error {
			_, err := postgres.NewGroupDeptRoleRepository(pool).DeleteTenantMappings(ctx, tenantID)
			return err
		},
	},
	{
		table: "group_tenant_role_mappings",
		// role_id replaces role_code as the readable column (ADR-0009).
		// group_key is excluded so the fault test can verify the fallback read path.
		cols:      "id, tenant_id, keycloak_group_name, role_id, record_version, created_at, updated_at",
		updateMsg: "update group_tenant_role_mappings",
		replace: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, name string) error {
			_, _, err := postgres.NewGroupTenantRoleRepository(pool).ReplaceMappings(ctx, tenantID, []domain.GroupTenantRoleMapping{{KeycloakGroupName: name, RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName}})
			return err
		},
		get: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) (int, error) {
			rows, err := postgres.NewGroupTenantRoleRepository(pool).GetMappings(ctx, tenantID)
			return len(rows), err
		},
		del: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) error {
			_, err := postgres.NewGroupTenantRoleRepository(pool).DeleteTenantMappings(ctx, tenantID)
			return err
		},
	},
	{
		table:     "group_dept_mappings",
		cols:      "id, tenant_id, keycloak_group_name, department_id, record_version, created_at, updated_at",
		updateMsg: "rename group_dept_mappings",
		replace: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, name string) error {
			_, _, err := postgres.NewGroupDeptRepository(pool).ReplaceMappings(ctx, tenantID, []domain.GroupDeptMapping{{KeycloakGroupName: name, DepartmentID: faultDepartmentID}})
			return err
		},
		get: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) (int, error) {
			rows, err := postgres.NewGroupDeptRepository(pool).GetMappings(ctx, tenantID)
			return len(rows), err
		},
		del: func(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID) error {
			_, err := postgres.NewGroupDeptRepository(pool).DeleteTenantMappings(ctx, tenantID)
			return err
		},
	},
}

// isInsufficientPrivilege reports whether err carries SQLSTATE 42501.
func isInsufficientPrivilege(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

func requireErrContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected an error containing %q, got %v", want, err)
	}
}

// TestRepoFault_RowScanError: a stored value the row type cannot hold
// (created_at no longer a timestamp) fails the scan — on GM-1/3/5 reads and
// on the reconcile's current-state read — instead of returning a bogus row.
func TestRepoFault_RowScanError(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	tenantID := uuid.New()
	for _, tg := range repoTargets {
		if err := tg.replace(ctx, db.app, tenantID, "Ops"); err != nil {
			t.Fatalf("%s seed: %v", tg.table, err)
		}
		db.exec(t, fmt.Sprintf(`ALTER TABLE %s ALTER COLUMN created_at DROP DEFAULT, ALTER COLUMN created_at TYPE text USING 'not-a-timestamp'`, tg.table))
	}
	for _, tg := range repoTargets {
		want := "scan " + tg.table + " row"
		_, err := tg.get(ctx, db.app, tenantID)
		requireErrContains(t, err, want)
		requireErrContains(t, tg.replace(ctx, db.app, tenantID, "Ops"), want)
	}
}

// TestRepoFault_StoredGroupKeyScanError: a NULL group_key fails
// storedGroupKeys' scan, and the reconcile aborts.
func TestRepoFault_StoredGroupKeyScanError(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	tenantID := uuid.New()
	for _, tg := range repoTargets {
		if err := tg.replace(ctx, db.app, tenantID, "Ops"); err != nil {
			t.Fatalf("%s seed: %v", tg.table, err)
		}
		db.exec(t, fmt.Sprintf(`ALTER TABLE %[1]s ALTER COLUMN group_key DROP NOT NULL; UPDATE %[1]s SET group_key = NULL`, tg.table))
		requireErrContains(t, tg.replace(ctx, db.app, tenantID, "Ops"), "scan stored group key")
	}
}

// TestRepoFault_StoredGroupKeyQueryError: the runtime role may read every
// column but group_key, so the current-state read succeeds and
// storedGroupKeys' query is refused.
func TestRepoFault_StoredGroupKeyQueryError(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	tenantID := uuid.New()
	for _, tg := range repoTargets {
		if err := tg.replace(ctx, db.app, tenantID, "Ops"); err != nil {
			t.Fatalf("%s seed: %v", tg.table, err)
		}
		db.exec(t, fmt.Sprintf(`REVOKE SELECT ON %[1]s FROM group_mapping_app; GRANT SELECT (%[2]s) ON %[1]s TO group_mapping_app`, tg.table, tg.cols))
		if n, err := tg.get(ctx, db.app, tenantID); err != nil || n != 1 {
			t.Fatalf("%s: reads without group_key must still work, got %d rows, err=%v", tg.table, n, err)
		}
		requireErrContains(t, tg.replace(ctx, db.app, tenantID, "Ops"), "read stored group keys")
	}
}

// TestRepoFault_UpdateExecError: a case-only rename goes through the bulk
// UPDATE; when the database refuses it the reconcile fails and nothing
// changes.
func TestRepoFault_UpdateExecError(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	tenantID := uuid.New()
	for _, tg := range repoTargets {
		if err := tg.replace(ctx, db.app, tenantID, "Ops"); err != nil {
			t.Fatalf("%s seed: %v", tg.table, err)
		}
		db.exec(t, "REVOKE UPDATE ON "+tg.table+" FROM group_mapping_app")
		err := tg.replace(ctx, db.app, tenantID, "ops")
		requireErrContains(t, err, tg.updateMsg)
		if !isInsufficientPrivilege(err) {
			t.Fatalf("%s: expected the insufficient_privilege cause to be preserved, got %v", tg.table, err)
		}
	}
}

// TestRepoFault_ReselectError: an AFTER INSERT trigger revokes the runtime
// role's SELECT inside the reconcile's own transaction, so only the final
// re-select fails. The transaction rolls back — revoke included — so the
// next read works and shows no partial write.
func TestRepoFault_ReselectError(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	db.exec(t, `CREATE FUNCTION revoke_app_select() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
BEGIN
    EXECUTE format('REVOKE SELECT ON %I FROM group_mapping_app', TG_TABLE_NAME);
    RETURN NULL;
END $$`)
	for _, tg := range repoTargets {
		db.exec(t, fmt.Sprintf(`CREATE TRIGGER trg_revoke_select AFTER INSERT ON %s FOR EACH STATEMENT EXECUTE FUNCTION revoke_app_select()`, tg.table))
		tenantID := uuid.New()
		requireErrContains(t, tg.replace(ctx, db.app, tenantID, "ops"), "reselect "+tg.table)
		if n, err := tg.get(ctx, db.app, tenantID); err != nil || n != 0 {
			t.Fatalf("%s: expected the failed reconcile rolled back (0 rows, SELECT restored), got %d rows, err=%v", tg.table, n, err)
		}
	}
}

// TestRepoFault_LockWaitCutByDeadline: a reconcile or offboarding delete
// waiting on the tenant's advisory lock when the request deadline expires
// fails with request_timeout — not the lock_timeout conflict (409) that
// lockTenantTable reserves for 55P03.
func TestRepoFault_LockWaitCutByDeadline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tg := range repoTargets {
		tenantID := uuid.New()
		locked, release := make(chan struct{}), make(chan struct{})
		holderDone := make(chan error, 1)
		go func() {
			holderDone <- pgcommon.RunInTx(ctx, adminDB, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
				if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tg.table+":"+tenantID.String()); err != nil {
					close(locked)
					return err
				}
				close(locked)
				<-release
				return nil
			})
		}()
		<-locked

		for op, call := range map[string]func(context.Context) error{
			"replace": func(ctx context.Context) error { return tg.replace(ctx, pgPool, tenantID, "ops") },
			"delete":  func(ctx context.Context) error { return tg.del(ctx, pgPool, tenantID) },
		} {
			callCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			err := call(callCtx)
			cancel()
			if code, _ := domain.CodeOf(err); code != domain.ErrCodeTimeout {
				t.Errorf("%s %s: expected request_timeout from the deadline-cut lock wait, got %v", tg.table, op, err)
			}
			if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "lock "+tg.table+" for tenant") {
				t.Errorf("%s %s: expected the cause to be the wrapped lock failure, got %v", tg.table, op, cause)
			}
		}
		close(release)
		if err := <-holderDone; err != nil {
			t.Fatalf("%s lock holder: %v", tg.table, err)
		}
	}
}

// TestGroupResolution_EmptyAndDuplicateNames: no names resolves to an empty
// (non-nil) result without a database call, and case variants of one name
// are looked up once.
func TestGroupResolution_EmptyAndDuplicateNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	resolver := postgres.NewGroupResolutionRepository(pgPool)

	res, err := resolver.ResolveGroups(ctx, uuid.New(), nil)
	if err != nil {
		t.Fatalf("empty resolve: %v", err)
	}
	if res.DeptRoleMappings == nil || res.TenantRoleMappings == nil || res.DeptMappings == nil ||
		len(res.DeptRoleMappings)+len(res.TenantRoleMappings)+len(res.DeptMappings) != 0 {
		t.Fatalf("expected empty non-nil slices, got %+v", res)
	}

	tenantID := uuid.New()
	if seedErr := repoTargets[0].replace(ctx, pgPool, tenantID, "Ops"); seedErr != nil {
		t.Fatalf("seed: %v", seedErr)
	}
	res, err = resolver.ResolveGroups(ctx, tenantID, []string{"Ops", "OPS", "ops"})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(res.DeptRoleMappings) != 1 {
		t.Fatalf("expected the case variants collapsed to one mapping, got %+v", res.DeptRoleMappings)
	}
}

// TestGroupResolution_PerTableQueryErrors: a failure on any of GM-I1's three
// lookups fails the whole resolution — never a partial result.
func TestGroupResolution_PerTableQueryErrors(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	resolver := postgres.NewGroupResolutionRepository(db.app)
	for _, tg := range repoTargets {
		db.exec(t, "REVOKE SELECT ON "+tg.table+" FROM group_mapping_app")
		res, err := resolver.ResolveGroups(ctx, uuid.New(), []string{"ops"})
		requireErrContains(t, err, "query "+tg.table+" by group name")
		if res.DeptRoleMappings != nil || res.TenantRoleMappings != nil || res.DeptMappings != nil {
			t.Fatalf("%s: expected a zero result on error, got %+v", tg.table, res)
		}
		db.exec(t, "GRANT SELECT ON "+tg.table+" TO group_mapping_app")
	}
	if _, err := resolver.ResolveGroups(ctx, uuid.New(), []string{"ops"}); err != nil {
		t.Fatalf("after restoring every grant: %v", err)
	}
}

// TestVerifyRuntime_CatalogQueryFailures: VerifyRuntime refuses to start
// when it cannot read the catalogs it checks, rather than passing by
// default.
func TestVerifyRuntime_CatalogQueryFailures(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	ctx := context.Background()
	if err := postgres.VerifyRuntime(ctx, db.app); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	for _, catalog := range []string{"pg_catalog.pg_roles", "pg_catalog.pg_policy"} {
		db.exec(t, "REVOKE SELECT ON "+catalog+" FROM PUBLIC")
		err := postgres.VerifyRuntime(ctx, db.app)
		requireErrContains(t, err, "verify runtime preconditions")
		if !isInsufficientPrivilege(err) {
			t.Errorf("%s: expected insufficient_privilege, got %v", catalog, err)
		}
		db.exec(t, "GRANT SELECT ON "+catalog+" TO PUBLIC")
		if err := postgres.VerifyRuntime(ctx, db.app); err != nil {
			t.Fatalf("after restoring %s: %v", catalog, err)
		}
	}

	// A count(*) shadowed (via the role's search_path) by an aggregate
	// returning text makes a row of the table-state query unscannable.
	db.exec(t, `CREATE SCHEMA shadow;
GRANT USAGE ON SCHEMA shadow TO group_mapping_app;
CREATE FUNCTION shadow.count_sfunc(text) RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT 'not-a-count'::text $$;
CREATE AGGREGATE shadow.count(*) (SFUNC = shadow.count_sfunc, STYPE = text, INITCOND = 'not-a-count');
ALTER ROLE group_mapping_app IN DATABASE `+db.name+` SET search_path = shadow, pg_catalog, public`)
	shadowed, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: db.appDSN, PGBouncerMode: true})
	if err != nil {
		t.Fatalf("shadowed pool: %v", err)
	}
	defer shadowed.Close()
	err = postgres.VerifyRuntime(ctx, shadowed)
	requireErrContains(t, err, "verify runtime preconditions")
	for _, sentinel := range []error{postgres.ErrUnsafeRuntimeRole, postgres.ErrRLSNotEnforced, postgres.ErrSchemaOutOfDate} {
		if errors.Is(err, sentinel) {
			t.Fatalf("expected a scan failure, not %v", err)
		}
	}
}

// TestRunMigrations_ErrorPaths: RunMigrations fails cleanly when it cannot
// connect, when the preflight cannot read pg_roles, and when the inbox
// schema cannot be created.
func TestRunMigrations_ErrorPaths(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	err := postgres.RunMigrations(ctx, "postgres://group_mapping:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	requireErrContains(t, err, "migration preflight connect")

	name := newEmptyDB(t)
	admin, err := testutil.NewPool(ctx, withDatabase(adminDSN, name))
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}
	defer admin.Close()
	app := withDatabase(appDSN, name)

	if execErr := testutil.Exec(ctx, admin, `REVOKE SELECT ON pg_catalog.pg_roles FROM PUBLIC`); execErr != nil {
		t.Fatalf("revoke pg_roles: %v", execErr)
	}
	err = postgres.RunMigrations(ctx, app)
	requireErrContains(t, err, "migration preflight:")
	if errors.Is(err, postgres.ErrUnsafeAppRole) {
		t.Fatalf("a failed preflight query must not read as an unsafe role: %v", err)
	}
	if execErr := testutil.Exec(ctx, admin, `GRANT SELECT ON pg_catalog.pg_roles TO PUBLIC`); execErr != nil {
		t.Fatalf("restore pg_roles: %v", execErr)
	}

	// The preflight now passes (the app role is safe), but the app role may
	// not create the inbox tables in public.
	err = postgres.RunMigrations(ctx, app, observability.FallbackLogger())
	requireErrContains(t, err, "apply platform-events inbox schema")
}
