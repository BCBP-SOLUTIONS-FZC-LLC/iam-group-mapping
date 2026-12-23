//go:build integration

package integration

// audit_fault_test.go drives the platform-audit adoption's database error
// branches (see db_fault_test.go for the fault-database pattern): an
// Enqueue that fails on the write's own transaction rolls the write back,
// the purge's lock and delete failures, and a library schema that cannot
// be applied.

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/auditoutbox"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// productionAuditor is an Auditor over a non-strict Enqueuer, as in main.
func productionAuditor(t *testing.T) *postgres.Auditor {
	t.Helper()
	enq, err := auditoutbox.NewEnqueuer(auditoutbox.EnqueueConfig{SourceService: auditSource})
	if err != nil {
		t.Fatal(err)
	}
	return postgres.NewAuditor(enq, 0)
}

// TestAuditFault_EnqueueDatabaseErrorRollsTheWriteBack: an outbox INSERT
// failing for a reason other than the row itself (here a trigger raising
// P0001; Enqueue swallows only classes 22/23 and 42501) is the producer's
// own database failing: the write and its audit entry roll back together.
func TestAuditFault_EnqueueDatabaseErrorRollsTheWriteBack(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	db.exec(t, `CREATE FUNCTION fail_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'outbox unavailable' USING ERRCODE = 'P0001'; END $$`)
	db.exec(t, `CREATE TRIGGER fail_audit BEFORE INSERT ON pending_audit_entries FOR EACH ROW EXECUTE FUNCTION fail_audit()`)
	auditor := productionAuditor(t)
	ctx := context.Background()
	rec := port.AuditRecord{
		EntryType: port.AuditEntryDeptRolesChanged, Action: "update",
		SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: uuid.NewString(),
	}

	writes := map[string]func(context.Context, uuid.UUID) error{
		"group_dept_role_mappings": func(ctx context.Context, tenantID uuid.UUID) error {
			_, _, err := postgres.NewGroupDeptRoleRepository(db.app).WithAuditor(auditor).ReplaceMappings(ctx, tenantID,
				[]domain.GroupDeptRoleMapping{{KeycloakGroupName: "g", RoleCode: domain.Reviewer}})
			return err
		},
		"group_tenant_role_mappings": func(ctx context.Context, tenantID uuid.UUID) error {
			_, _, err := postgres.NewGroupTenantRoleRepository(db.app).WithAuditor(auditor).ReplaceMappings(ctx, tenantID,
				[]domain.GroupTenantRoleMapping{{KeycloakGroupName: "g", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}})
			return err
		},
		"group_dept_mappings": func(ctx context.Context, tenantID uuid.UUID) error {
			_, _, err := postgres.NewGroupDeptRepository(db.app).WithAuditor(auditor).ReplaceMappings(ctx, tenantID,
				[]domain.GroupDeptMapping{{KeycloakGroupName: "g", DepartmentID: faultDepartmentID}})
			return err
		},
		"purge": func(ctx context.Context, tenantID uuid.UUID) error {
			_, err := postgres.NewTenantPurgeRepository(db.app, auditor).PurgeTenantMappings(ctx, tenantID)
			return err
		},
	}
	for name, write := range writes {
		tenantID := uuid.New()
		err := write(port.WithAuditRecord(ctx, rec), tenantID)
		requireErrContains(t, err, "enqueue "+port.AuditEntryDeptRolesChanged+" audit entry")
		if name == "purge" {
			continue
		}
		var n int
		if qErr := testutil.QueryRowScan(ctx, db.admin, []any{&n}, `SELECT count(*) FROM `+name+` WHERE tenant_id = $1`, tenantID); qErr != nil {
			t.Fatal(qErr)
		}
		if n != 0 {
			t.Fatalf("%s: the write must roll back with its audit entry, %d rows left", name, n)
		}
	}
}

// TestAuditFault_PurgeDeleteError: a DELETE the runtime role may not run
// fails the whole purge (nothing deleted, no audit entry).
func TestAuditFault_PurgeDeleteError(t *testing.T) {
	t.Parallel()
	db := newFaultDB(t)
	db.exec(t, `REVOKE DELETE ON group_dept_mappings FROM group_mapping_app`)
	tenantID := uuid.New()
	if _, _, err := postgres.NewGroupDeptRoleRepository(db.app).ReplaceMappings(context.Background(), tenantID,
		[]domain.GroupDeptRoleMapping{{KeycloakGroupName: "g", RoleCode: domain.Reviewer}}); err != nil {
		t.Fatal(err)
	}
	_, err := postgres.NewTenantPurgeRepository(db.app, productionAuditor(t)).PurgeTenantMappings(context.Background(), tenantID)
	requireErrContains(t, err, "delete group_dept_mappings for tenant")
	var n int
	if qErr := testutil.QueryRowScan(context.Background(), db.admin, []any{&n}, `SELECT count(*) FROM group_dept_role_mappings WHERE tenant_id = $1`, tenantID); qErr != nil {
		t.Fatal(qErr)
	}
	if n != 1 {
		t.Fatalf("a failed purge must delete nothing, %d of 1 rows left", n)
	}
}

// TestAuditFault_PurgeLockWaitCutByDeadline: the purge waits on each
// table's reconcile lock; a deadline expiring there fails it.
func TestAuditFault_PurgeLockWaitCutByDeadline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tenantID := uuid.New()
	locked, release := make(chan struct{}), make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- pgcommon.RunInTx(ctx, adminDB, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
			_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "group_dept_role_mappings:"+tenantID.String())
			close(locked)
			if err != nil {
				return err
			}
			<-release
			return nil
		})
	}()
	<-locked
	callCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_, err := postgres.NewTenantPurgeRepository(pgPool, nil).PurgeTenantMappings(callCtx, tenantID)
	cancel()
	close(release)
	if holderErr := <-holderDone; holderErr != nil {
		t.Fatal(holderErr)
	}
	if code, _ := domain.CodeOf(err); code != domain.ErrCodeTimeout {
		t.Fatalf("expected request_timeout, got %v", err)
	}
}

// TestRunMigrations_AuditSchemaError: a pending_audit_entries the library
// does not recognize stops RunMigrations before this service's migrations.
func TestRunMigrations_AuditSchemaError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := newEmptyDB(t)
	admin, err := testutil.NewPool(ctx, withDatabase(adminDSN, name))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if execErr := testutil.Exec(ctx, admin, `CREATE TABLE pending_audit_entries (id int)`); execErr != nil {
		t.Fatal(execErr)
	}
	err = postgres.RunMigrations(ctx, withDatabase(adminDSN, name), observability.FallbackLogger())
	requireErrContains(t, err, "apply platform-audit outbox schema")
}
