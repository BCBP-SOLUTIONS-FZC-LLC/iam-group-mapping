//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audit"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/auditoutbox"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audittest"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

// Platform-audit adoption (iam-adopters guide §5.4): one integration test
// per audited action asserts enqueue-on-commit, plus rollback, RLS and the
// runner's delivery from the NOBYPASSRLS drainer role.

const auditSource = "iam-group-mapping"

func newTestEnqueuer(t *testing.T) *auditoutbox.Enqueuer {
	t.Helper()
	// Strict: a validation or insert failure fails the test instead of
	// being logged and skipped.
	enq, err := auditoutbox.NewEnqueuer(auditoutbox.EnqueueConfig{SourceService: auditSource, Strict: true})
	if err != nil {
		t.Fatalf("enqueuer: %v", err)
	}
	return enq
}

type pendingRow struct {
	key   string
	entry audit.Entry
}

// pendingAuditRows reads tenantID's outbox rows as the admin (BYPASSRLS).
func pendingAuditRows(t *testing.T, tenantID uuid.UUID) []pendingRow {
	t.Helper()
	var out []pendingRow
	err := pgcommon.RunInTx(context.Background(), adminDB, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		rows, err := tx.Query(ctx, `SELECT idempotency_key, entry FROM pending_audit_entries WHERE tenant_id = $1 ORDER BY created_at, id`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r pendingRow
			var raw []byte
			if err := rows.Scan(&r.key, &raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &r.entry); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("read pending_audit_entries: %v", err)
	}
	return out
}

func auditMetadata(t *testing.T, e audit.Entry) map[string]any {
	t.Helper()
	var md map[string]any
	if err := json.Unmarshal(e.Metadata, &md); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	return md
}

var auditActor = domain.Actor{UserID: uuid.NewString(), Roles: []string{"tenant_owner"}}

func TestAudit_EveryEmittedTypeIsKnownToAuditLog(t *testing.T) {
	audittest.RequireKnownTypes(t, port.AuditEntryTypes...)
	kt, ok := audittest.LookupType(port.AuditEntryPurged)
	if !ok || !kt.AllowedFrom(auditSource) {
		t.Fatalf("%s must be accepted from %s", port.AuditEntryPurged, auditSource)
	}
}

func TestAudit_AppRoleCanEnqueue(t *testing.T) {
	if err := auditoutbox.CheckEnqueueAccess(context.Background(), pgPool); err != nil {
		t.Fatalf("CheckEnqueueAccess on the app pool: %v", err)
	}
}

// GM-2, GM-4 and GM-5 through the service: one entry per committed PUT, in
// the write's transaction, with the documented shape.
func TestAudit_ReconcileEnqueuesOneEntryPerCommittedPUT(t *testing.T) {
	financeID := uuid.New()
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(catalogDepartmentsBody(
			map[string]any{"id": financeID, "code": "FINANCE", "name": "Finance", "is_active": true},
		))
	}))
	defer catalogSrv.Close()
	auditor := postgres.NewAuditor(newTestEnqueuer(t), 0)
	svc := newAuditedTestService(t, catalogSrv, auditor)
	ctx := context.Background()

	cases := []struct {
		entryType string
		write     func(tenantID uuid.UUID) error
		names     []string
	}{
		{port.AuditEntryDeptRolesChanged, func(tenantID uuid.UUID) error {
			_, err := svc.ReplaceDeptRoleMappings(ctx, tenantID, auditActor, []domain.GroupDeptRoleMapping{
				{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
				{KeycloakGroupName: "approvers", RoleCode: domain.Approver},
			})
			return err
		}, []string{"reviewers", "approvers"}},
		{port.AuditEntryDeptsChanged, func(tenantID uuid.UUID) error {
			_, err := svc.ReplaceDeptMappings(ctx, tenantID, auditActor, []domain.GroupDeptMapping{
				{KeycloakGroupName: "finance-team", DepartmentID: financeID},
			})
			return err
		}, []string{"finance-team"}},
		{port.AuditEntryTenantRolesChanged, func(tenantID uuid.UUID) error {
			_, err := svc.ReplaceTenantRoleMappings(ctx, tenantID, auditActor, []domain.GroupTenantRoleMapping{
				{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName},
			})
			return err
		}, []string{"admins"}},
	}
	for _, tc := range cases {
		t.Run(tc.entryType, func(t *testing.T) {
			tenantID := uuid.New()
			before := time.Now().Add(-time.Second)
			if err := tc.write(tenantID); err != nil {
				t.Fatalf("write: %v", err)
			}
			rows := pendingAuditRows(t, tenantID)
			if len(rows) != 1 {
				t.Fatalf("expected 1 outbox row, got %d", len(rows))
			}
			e := rows[0].entry
			if e.EntryType != tc.entryType || e.Action != "update" || e.SourceEventType != port.AuditSourceEventGroupMappingChanged ||
				e.SourceService != auditSource || e.TenantID != tenantID {
				t.Fatalf("unexpected entry: %+v", e)
			}
			if e.Actor.Type != audit.ActorUser || e.Actor.ID != auditActor.UserID {
				t.Fatalf("actor must be the reconciling user, got %+v", e.Actor)
			}
			if e.Target == nil || e.Target.Type != "tenant" || e.Target.ID != tenantID.String() {
				t.Fatalf("target must be the tenant, got %+v", e.Target)
			}
			if e.OccurredAt.Before(before) || e.OccurredAt.After(time.Now()) {
				t.Fatalf("occurred_at %s not taken during the write", e.OccurredAt)
			}
			md := auditMetadata(t, e)
			if got := md["mapping_count"]; got != float64(len(tc.names)) {
				t.Fatalf("mapping_count = %v, want %d", got, len(tc.names))
			}
			if got, _ := json.Marshal(md["group_names"]); string(got) != mustJSON(t, tc.names) {
				t.Fatalf("group_names = %s, want %v", got, tc.names)
			}

			// An identical second PUT is still one committed reconcile: a
			// second entry, under a different key.
			if err := tc.write(tenantID); err != nil {
				t.Fatalf("second write: %v", err)
			}
			rows = pendingAuditRows(t, tenantID)
			if len(rows) != 2 || rows[0].key == rows[1].key {
				t.Fatalf("expected 2 rows with distinct keys, got %d", len(rows))
			}
		})
	}
}

// A write that rolls back leaves no audit entry (PA-INV-3).
func TestAudit_RolledBackWriteEnqueuesNothing(t *testing.T) {
	repo := postgres.NewGroupTenantRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(newTestEnqueuer(t), 0))
	tenantID := uuid.New()
	ctx := port.WithAuditRecord(context.Background(), port.AuditRecord{
		EntryType: port.AuditEntryTenantRolesChanged, Action: "update",
		SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: auditActor.UserID,
	})
	_, _, err := repo.ReplaceMappings(ctx, tenantID,
		[]domain.GroupTenantRoleMapping{{KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName}},
		func([]domain.GroupTenantRoleMapping) error { return domain.ErrRoleAssignmentForbidden })
	if err == nil {
		t.Fatal("expected the guard to fail the write")
	}
	if rows := pendingAuditRows(t, tenantID); len(rows) != 0 {
		t.Fatalf("a rolled-back write must leave no audit row, got %d", len(rows))
	}
}

// A repository without an auditor, or a context without a record, writes
// no audit row and still succeeds.
func TestAudit_NoRecordNoRow(t *testing.T) {
	tenantID := uuid.New()
	repo := postgres.NewGroupDeptRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(newTestEnqueuer(t), 0))
	if _, _, err := repo.ReplaceMappings(context.Background(), tenantID, []domain.GroupDeptRoleMapping{
		{KeycloakGroupName: "g", RoleCode: domain.Reviewer},
	}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if rows := pendingAuditRows(t, tenantID); len(rows) != 0 {
		t.Fatalf("expected no audit row, got %d", len(rows))
	}
}

// A non-UUID actor fails validation: the write commits, the entry is
// skipped (non-strict Enqueuer, as in production).
func TestAudit_InvalidActorNeverFailsTheWrite(t *testing.T) {
	enq, err := auditoutbox.NewEnqueuer(auditoutbox.EnqueueConfig{SourceService: auditSource})
	if err != nil {
		t.Fatalf("enqueuer: %v", err)
	}
	repo := postgres.NewGroupDeptRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(enq, 0))
	tenantID := uuid.New()
	ctx := port.WithAuditRecord(context.Background(), port.AuditRecord{
		EntryType: port.AuditEntryDeptRolesChanged, Action: "update",
		SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: "not-a-uuid",
	})
	result, _, err := repo.ReplaceMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: "g", RoleCode: domain.Reviewer}})
	if err != nil || len(result) != 1 {
		t.Fatalf("the write must commit: %v (%d rows)", err, len(result))
	}
	if rows := pendingAuditRows(t, tenantID); len(rows) != 0 {
		t.Fatalf("an invalid entry must not be written, got %d", len(rows))
	}
}

// Group names past the 8 KiB metadata limit are truncated, never dropped.
func TestAudit_OversizedGroupNamesAreTruncated(t *testing.T) {
	repo := postgres.NewGroupDeptRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(newTestEnqueuer(t), 0))
	tenantID := uuid.New()
	var desired []domain.GroupDeptRoleMapping
	var names []string
	for i := range 200 {
		n := strings.Repeat("g", 100) + uuid.NewString()[:8] + string(rune('a'+i%26))
		desired = append(desired, domain.GroupDeptRoleMapping{KeycloakGroupName: n, RoleCode: domain.Reviewer})
		names = append(names, n)
	}
	ctx := port.WithAuditRecord(context.Background(), port.AuditRecord{
		EntryType: port.AuditEntryDeptRolesChanged, Action: "update",
		SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: auditActor.UserID,
		Metadata: map[string]any{"group_names": names, "mapping_count": len(names)},
	})
	if _, _, err := repo.ReplaceMappings(ctx, tenantID, desired); err != nil {
		t.Fatalf("write: %v", err)
	}
	rows := pendingAuditRows(t, tenantID)
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	// jsonb re-serializes with spaces; the limit is on the compact form.
	var compact bytes.Buffer
	if err := json.Compact(&compact, rows[0].entry.Metadata); err != nil {
		t.Fatal(err)
	}
	if n := compact.Len(); n > audit.DefaultMaxMetadataBytes {
		t.Fatalf("metadata is %d bytes", n)
	}
	md := auditMetadata(t, rows[0].entry)
	if md["group_names_truncated"] != true || md["mapping_count"] != float64(200) {
		t.Fatalf("expected truncation flag and the full count, got truncated=%v count=%v", md["group_names_truncated"], md["mapping_count"])
	}
	if kept := md["group_names"].([]any); len(kept) == 0 || len(kept) >= 200 {
		t.Fatalf("expected a non-empty prefix of the names, got %d", len(kept))
	}
}

// The TenantMembershipsPurged cascade: deletes and its entry in one
// transaction, keyed and dated by the event, so a redelivery adds nothing.
func TestAudit_PurgeEnqueuesOneEntryPerEvent(t *testing.T) {
	ctx := context.Background()
	tenantID := uuid.New()
	tctx := context.Background()
	if _, _, err := postgres.NewGroupDeptRoleRepository(pgPool).ReplaceMappings(tctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: "a", RoleCode: domain.Reviewer}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := postgres.NewGroupTenantRoleRepository(pgPool).ReplaceMappings(tctx, tenantID, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "b", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}, {KeycloakGroupName: "c", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName}}); err != nil {
		t.Fatal(err)
	}

	enq := newTestEnqueuer(t)
	purger := postgres.NewTenantPurgeRepository(pgPool, postgres.NewAuditor(enq, 0))
	eventID := uuid.New()
	eventTime := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC)
	rec := port.AuditRecord{
		EntryType: port.AuditEntryPurged, Action: "delete", SourceEventType: port.AuditSourceEventGroupMappingsPurged,
		SystemActor: true, OccurredAt: eventTime, KeyParts: []string{"purged", eventID.String()}, Metadata: map[string]any{"event_id": eventID.String()},
	}
	counts, err := purger.PurgeTenantMappings(port.WithAuditRecord(ctx, rec), tenantID)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if counts != (port.PurgeCounts{DeptRole: 1, TenantRole: 2, Dept: 0}) {
		t.Fatalf("unexpected counts %+v", counts)
	}
	rows := pendingAuditRows(t, tenantID)
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	// The strict key form (platform-audit LLD §5.3): fixed from the first
	// release, since switching forms later would change every key.
	if want := enq.NewKeyStrict("purged", eventID.String()); rows[0].key != want {
		t.Fatalf("purge key = %s, want NewKeyStrict(purged, event id) = %s", rows[0].key, want)
	}
	if rows[0].key == enq.NewKey("purged", eventID.String()) {
		t.Fatal("purge key must not be the non-strict NewKey form")
	}
	e := rows[0].entry
	if e.EntryType != port.AuditEntryPurged || e.Actor != audit.SystemActor() || !e.OccurredAt.Equal(eventTime) ||
		e.Target == nil || e.Target.Type != "tenant" || e.Target.ID != tenantID.String() {
		t.Fatalf("unexpected purge entry: %+v", e)
	}
	md := auditMetadata(t, e)
	if md["event_id"] != eventID.String() || md["dept_role_deleted"] != float64(1) || md["tenant_role_deleted"] != float64(2) || md["dept_deleted"] != float64(0) {
		t.Fatalf("unexpected purge metadata: %v", md)
	}

	// Redelivery: nothing left to delete, and the same key is a no-op.
	again, err := purger.PurgeTenantMappings(port.WithAuditRecord(ctx, rec), tenantID)
	if err != nil || again != (port.PurgeCounts{}) {
		t.Fatalf("redelivery: %v %+v", err, again)
	}
	if rows := pendingAuditRows(t, tenantID); len(rows) != 1 {
		t.Fatalf("a redelivered purge must not add a row, got %d", len(rows))
	}
}

// The app role sees only its tenant's outbox rows and cannot change them.
func TestAudit_OutboxIsTenantIsolatedForTheAppRole(t *testing.T) {
	ctx := context.Background()
	tenantA, tenantB := uuid.New(), uuid.New()
	repo := postgres.NewGroupDeptRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(newTestEnqueuer(t), 0))
	for _, tenantID := range []uuid.UUID{tenantA, tenantB} {
		wctx := port.WithAuditRecord(ctx, port.AuditRecord{
			EntryType: port.AuditEntryDeptRolesChanged, Action: "update",
			SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: auditActor.UserID,
		})
		if _, _, err := repo.ReplaceMappings(wctx, tenantID, []domain.GroupDeptRoleMapping{{KeycloakGroupName: "g", RoleCode: domain.Reviewer}}); err != nil {
			t.Fatal(err)
		}
	}
	appPool, err := testutil.NewPool(ctx, appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer appPool.Close()

	err = pgcommon.RunInTx(ctx, appPool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
		if _, execErr := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantA.String()); execErr != nil {
			return execErr
		}
		var other int
		if scanErr := tx.QueryRow(ctx, `SELECT count(*) FROM pending_audit_entries WHERE tenant_id = $1`, tenantB).Scan(&other); scanErr != nil {
			return scanErr
		}
		if other != 0 {
			t.Errorf("tenant A's session sees %d of tenant B's rows", other)
		}
		var own int
		if scanErr := tx.QueryRow(ctx, `SELECT count(*) FROM pending_audit_entries`).Scan(&own); scanErr != nil {
			return scanErr
		}
		if own != 1 {
			t.Errorf("tenant A's session sees %d rows, want its 1", own)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`DELETE FROM pending_audit_entries`, `UPDATE pending_audit_entries SET attempts = attempts`} {
		err := pgcommon.RunInTx(ctx, appPool, pgcommon.TxOptions{}, func(ctx context.Context, tx pgcommon.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		})
		if err == nil || pgcommon.SQLState(err) != "42501" {
			t.Fatalf("%s as group_mapping_app: expected permission denied, got %v", stmt, err)
		}
	}
}

// The runner, on the NOBYPASSRLS drainer role, sees every tenant's rows
// (NewRunner's catalog check passes) and delivers them to Audit Log.
func TestAudit_RunnerDeliversFromTheDrainerRole(t *testing.T) {
	ctx := context.Background()
	server := audittest.NewServer(t)
	enq := newTestEnqueuer(t)
	repo := postgres.NewGroupTenantRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(enq, 0))
	tenants := []uuid.UUID{uuid.New(), uuid.New()}
	for _, tenantID := range tenants {
		wctx := port.WithAuditRecord(ctx, port.AuditRecord{
			EntryType: port.AuditEntryTenantRolesChanged, Action: "update",
			SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: auditActor.UserID,
			Metadata: map[string]any{"group_names": []string{"admins"}, "mapping_count": 1},
		})
		if _, _, err := repo.ReplaceMappings(wctx, tenantID, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}}); err != nil {
			t.Fatal(err)
		}
	}

	drainer, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: drainerDSN, PGBouncerMode: true, MaxConns: 2, PoolName: "audit_drainer"})
	if err != nil {
		t.Fatalf("drainer pool: %v", err)
	}
	defer drainer.Close()
	runner, err := auditoutbox.NewRunner(auditoutbox.Config{
		Pool: drainer, Client: server.Client(auditSource), Enqueuer: enq,
		SystemActor: audit.SystemActor(), PurgeInterval: 0,
	})
	if err != nil {
		t.Fatalf("NewRunner on the drainer role: %v", err)
	}
	defer func() { _ = runner.Stop(context.Background()) }()

	for range 10 {
		if _, err := runner.DrainOnce(ctx); err != nil {
			t.Fatalf("drain: %v", err)
		}
		if len(pendingAuditRows(t, tenants[0]))+len(pendingAuditRows(t, tenants[1])) == 0 {
			break
		}
	}
	for _, tenantID := range tenants {
		server.AssertRecorded(t, audittest.Match{EntryType: port.AuditEntryTenantRolesChanged, TenantID: tenantID, Action: "update"})
		if rows := pendingAuditRows(t, tenantID); len(rows) != 0 {
			t.Fatalf("delivered rows must leave the outbox, %d left for %s", len(rows), tenantID)
		}
	}
	server.AssertNoDuplicates(t)
	server.AssertStableKeys(t)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
