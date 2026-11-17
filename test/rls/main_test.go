//go:build rls

// Package rls exercises the Row-Level Security guarantees required by the
// LLD directly against PostgreSQL, independent of the Go repository layer:
// fail-closed behavior with no tenant GUC bound, cross-tenant read/write/
// update denial, and the absence of any GUC leakage across transactions
// sharing a pooled connection (the PgBouncer transaction-pooling scenario).
// Run with: go test -tags=rls ./test/rls/...
package rls

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

var (
	adminDB *pgcommon.Pool
	appDSN  string
	// drainerDSN is group_mapping_audit_drainer's (platform-audit runner).
	drainerDSN string
)

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func runTestMain(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pg, teardown, err := testutil.StartPostgres(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start postgres:", err)
		return 1
	}
	defer teardown()

	admin, err := testutil.NewPool(ctx, pg.AdminDSN)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect admin pool:", err)
		return 1
	}
	adminDB = admin
	defer adminDB.Close()

	appDSN = pg.AppDSN
	drainerDSN = pg.DrainerDSN

	return m.Run()
}

// newAppPool builds a fresh app-role pool with exactly one connection, so
// sequential Acquire calls are guaranteed to reuse the SAME physical
// connection — this is what makes it possible to test for GUC leakage
// across "different" transactions the way PgBouncer's transaction pooling
// mode would multiplex them onto one server connection. No GUCProvider:
// these tests bind app.tenant_id themselves via set_config.
func newAppPool(ctx context.Context, t *testing.T) *pgcommon.Pool {
	t.Helper()
	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{
		DSN:           appDSN,
		MaxConns:      1,
		MinConns:      1,
		PGBouncerMode: true,
	})
	if err != nil {
		t.Fatalf("connect app pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}
