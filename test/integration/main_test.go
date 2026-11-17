//go:build integration

// Package integration contains Testcontainers-backed integration tests
// (real PostgreSQL, real Valkey) verifying transactional repository
// behavior, cache invalidation, and catalog validation end to end through
// the service layer. Run with: go test -tags=integration ./test/integration/...
package integration

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
)

var (
	pgPool   *pgcommon.Pool
	adminDB  *pgcommon.Pool
	appDSN   string
	adminDSN string
	// drainerDSN is group_mapping_audit_drainer's (platform-audit runner).
	drainerDSN string
	redisC     *redis.Client
)

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func runTestMain(m *testing.M) int {
	// gincommon refuses to build collectors before its metrics identity is
	// set (observability.NewMetricsOn needs it).
	observability.InitForTest()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pg, pgTeardown, err := testutil.StartPostgres(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start postgres:", err)
		return 1
	}
	defer pgTeardown()

	valkeyAddr, valkeyTeardown, err := testutil.StartValkey(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start valkey:", err)
		return 1
	}
	defer valkeyTeardown()

	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{
		DSN:           pg.AppDSN,
		GUCProvider:   pgcommon.GUCSetFromContext,
		PGBouncerMode: true,
		// The production defaults (cmd/group-mapping finalizePgConfig),
		// applied per transaction by pgcommon.
		StatementTimeout: 5 * time.Second,
		LockTimeout:      3 * time.Second,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect app pool:", err)
		return 1
	}
	pgPool = pool
	appDSN = pg.AppDSN
	adminDSN = pg.AdminDSN
	drainerDSN = pg.DrainerDSN
	defer pgPool.Close()

	admin, err := testutil.NewPool(ctx, pg.AdminDSN)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect admin pool:", err)
		return 1
	}
	adminDB = admin
	defer adminDB.Close()

	redisC = redis.NewClient(&redis.Options{Addr: valkeyAddr})
	defer redisC.Close()

	return m.Run()
}

// testOwner is the Actor used where a test exercises the reconcile itself,
// not the role-assignment rules: a tenant_owner may change every mapping.
var testOwner = domain.Actor{UserID: "test-owner", Roles: []string{"tenant_owner"}}
