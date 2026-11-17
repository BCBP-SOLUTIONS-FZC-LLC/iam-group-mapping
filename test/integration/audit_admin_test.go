//go:build integration

package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audit"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/auditoutbox"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audittest"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// TestAuditAdmin_ListsAndRequeuesParkedRows runs the real binary's
// `audit-admin` against the drainer role: a row Audit Log rejected is
// parked, `list` shows it, `requeue` replays it and writes its own
// config.audit_delivery.requeued entry.
func TestAuditAdmin_ListsAndRequeuesParkedRows(t *testing.T) {
	ctx := context.Background()
	bin := filepath.Join(t.TempDir(), "group-mapping")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/group-mapping").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	tenantID := uuid.New()
	server := audittest.NewServer(t)
	server.RespondFor(port.AuditEntryTenantRolesChanged, audittest.Response{Status: 422, Code: "INVALID_ENTRY"})
	enq := newTestEnqueuer(t)
	repo := postgres.NewGroupTenantRoleRepository(pgPool).WithAuditor(postgres.NewAuditor(enq, 0))
	wctx := port.WithAuditRecord(ctx, port.AuditRecord{
		EntryType: port.AuditEntryTenantRolesChanged, Action: "update",
		SourceEventType: port.AuditSourceEventGroupMappingChanged, ActorUserID: auditActor.UserID,
		Metadata: map[string]any{"group_names": []string{"admins"}, "mapping_count": 1},
	})
	if _, _, err := repo.ReplaceMappings(wctx, tenantID, []domain.GroupTenantRoleMapping{{KeycloakGroupName: "admins", RoleCode: domain.TenantAdmin}}); err != nil {
		t.Fatal(err)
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
		t.Fatalf("NewRunner: %v", err)
	}
	defer func() { _ = runner.Stop(context.Background()) }()
	if _, drainErr := runner.DrainOnce(ctx); drainErr != nil {
		t.Fatalf("drain: %v", drainErr)
	}
	// A direct (non-PgBouncer) pool for the checks: platform-audit v0.1.0's
	// id filter cannot be encoded in PgBouncer mode (see auditadmin.go).
	direct, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: drainerDSN, MaxConns: 1, PoolName: "audit_admin_check"})
	if err != nil {
		t.Fatalf("direct pool: %v", err)
	}
	defer direct.Close()
	parked, err := auditoutbox.ListFailed(ctx, direct, auditoutbox.Filter{EntryType: port.AuditEntryTenantRolesChanged}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var rowID string
	for _, r := range parked {
		if r.TenantID == tenantID {
			rowID = r.ID.String()
		}
	}
	if rowID == "" {
		t.Fatalf("the rejected entry was not parked: %+v", parked)
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"audit-admin"}, args...)...)
		cmd.Env = append(os.Environ(), "AUDIT_DRAINER_DATABASE_URL="+drainerDSN, "PG_BOUNCER_MODE=false")
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			t.Fatalf("audit-admin %v: %v\n%s", args, runErr, out)
		}
		return string(out)
	}

	if out := run("list", "-id", rowID); !strings.Contains(out, rowID) || !strings.Contains(out, "1 row(s)") {
		t.Fatalf("list did not show the parked row:\n%s", out)
	}
	operator := uuid.NewString()
	if out := run("requeue", "-id", rowID, "-operator", operator, "-reason", "fixed upstream"); !strings.Contains(out, "requeue: 1 row(s)") {
		t.Fatalf("requeue did not replay the row:\n%s", out)
	}
	left, err := auditoutbox.ListFailed(ctx, direct, auditoutbox.Filter{IDs: []uuid.UUID{uuid.MustParse(rowID)}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("row still parked after requeue: %+v", left)
	}
	var requeued bool
	for _, r := range pendingAuditRows(t, tenantID) {
		if r.entry.EntryType == auditoutbox.EntryTypeRequeued {
			requeued = true
		}
	}
	if !requeued {
		t.Fatal("requeue wrote no config.audit_delivery.requeued entry")
	}
}

// TestAuditAdmin_IDFilterInPgBouncerMode_KnownLibraryIssue pins the
// platform-audit v0.1.0 bug: the operator helpers' id filter cannot be
// encoded on a PgBouncer-mode pool. When the library fix lands this test
// fails; delete it and the "Known issue" note in auditadmin.go.
func TestAuditAdmin_IDFilterInPgBouncerMode_KnownLibraryIssue(t *testing.T) {
	ctx := context.Background()
	bouncer, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: drainerDSN, PGBouncerMode: true, MaxConns: 1, PoolName: "audit_admin_bouncer"})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer bouncer.Close()
	_, err = auditoutbox.ListFailed(ctx, bouncer, auditoutbox.Filter{IDs: []uuid.UUID{uuid.New()}}, 1)
	if err == nil || !strings.Contains(err.Error(), "unable to encode") {
		t.Fatalf("expected the v0.1.0 encode error, got %v: the library is fixed — remove this test and the known-issue note", err)
	}
}
