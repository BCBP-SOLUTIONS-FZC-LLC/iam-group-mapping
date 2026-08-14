//go:build e2e

// Package e2e exercises the full stack — real PostgreSQL, real Valkey, the
// HTTP adapter, the service layer, and the repositories — through the
// flow described by the LLD: GM-2 (configure) -> GM-I1 (JIT resolution,
// cold cache) -> cache population -> GM-I1 again (warm cache hit path).
// Run with: go test -tags=e2e ./test/e2e/...
package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"
	pgcommon "github.com/bcbp/platform-pgcommon"

	"encoding/json"
	"io"
	"log/slog"

	noopmetric "go.opentelemetry.io/otel/metric/noop"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

var (
	pgPool  *pgcommon.Pool
	redisC  *redis.Client
	handler http.Handler
	cache   *valkey.Cache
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

	redisC = redis.NewClient(&redis.Options{Addr: valkeyAddr})
	defer redisC.Close()
	cache = valkey.NewCache(redisC)

	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"code": "engineering", "name": "Engineering", "active": true},
		})
	}))
	defer catalogSrv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tracer := nooptrace.NewTracerProvider().Tracer("e2e")
	metrics, err := observability.NewMetrics(noopmetric.NewMeterProvider().Meter("e2e"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "build metrics:", err)
		return 1
	}

	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	catalogClient := catalogclient.NewClient(catalogSrv.URL, catalogSrv.Client(), cache, logger, tracer)

	groupMappingService := service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, catalogClient, metrics, logger, tracer)

	router := httpadapter.NewRouter(groupMappingService, pgPool, cache, catalogClient, metrics, logger, tracer, httpadapter.DocsConfig{Environment: "test"})
	handler = router.Handler()

	return m.Run()
}
