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

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	httpadapter "github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/inbound/http"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/catalogclient"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/postgres"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/valkey"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/service"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/test/testutil"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"

	"encoding/json"

	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"
)

var (
	pgPool  *pgcommon.Pool
	redisC  *redis.Client
	handler http.Handler
	cache   *valkey.Cache

	// engineeringDeptID is the fixed department id the stub Catalog Service
	// in TestMain reports as valid; e2e tests reference it directly when
	// building GM-4 dept-mapping request bodies.
	engineeringDeptID = uuid.New()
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

	pool, err := pgcommon.NewPool(ctx, pgcommon.Config{
		DSN:           pg.AppDSN,
		GUCProvider:   pgcommon.GUCSetFromContext,
		PGBouncerMode: true,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect app pool:", err)
		return 1
	}
	pgPool = pool
	defer pgPool.Close()

	redisC = redis.NewClient(&redis.Options{Addr: valkeyAddr})
	defer redisC.Close()
	cache = valkey.NewCache(redisC, valkey.CacheConfig{})

	// Mirrors CAT-I1's exact wire shape (Catalog Service LLD §7.1):
	// {"departments": [{"id","code","name","is_system","is_active","record_version"}], "as_of": "..."}.
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"departments": []map[string]any{
				{"id": engineeringDeptID, "code": "engineering", "name": "Engineering", "is_active": true},
			},
			"as_of": "2026-08-13T10:00:00Z",
		})
	}))
	defer catalogSrv.Close()

	var logger port.Logger
	tracer := nooptrace.NewTracerProvider().Tracer("e2e")
	metrics, err := observability.NewMetricsOn(prometheus.NewRegistry(), "iam", "test")
	if err != nil {
		fmt.Fprintln(os.Stderr, "build metrics:", err)
		return 1
	}

	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	catalogClient := catalogclient.NewClient(catalogSrv.URL, catalogSrv.Client(), cache, metrics, logger, tracer)

	groupMappingService := service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, catalogClient, metrics, logger, tracer)

	router := httpadapter.NewRouter(groupMappingService, pgPool, cache, catalogClient, logger, tracer, "e2e-test", httpadapter.DocsConfig{Environment: "test"})
	handler = router.Handler()

	return m.Run()
}
