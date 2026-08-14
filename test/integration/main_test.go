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

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/bcbp/group-mapping-jit-config/test/testutil"
	pgcommon "github.com/bcbp/platform-pgcommon"
)

var (
	pgPool  *pgcommon.Pool
	adminDB *pgxpool.Pool
	redisC  *redis.Client
)

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func runTestMain(m *testing.M) int {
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

	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{DSN: pg.AppDSN})
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect app pool:", err)
		return 1
	}
	pgPool = pool
	defer pgPool.Close()

	admin, err := pgxpool.New(ctx, pg.AdminDSN)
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
