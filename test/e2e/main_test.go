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
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	"github.com/bcbp/group-mapping-jit-config/test/testutil"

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
	// gincommon refuses to build collectors before its metrics identity is
	// set (observability.NewMetricsOn needs it). NewRouter re-applies the
	// identity with the service name from APP_NAME, so drop any value
	// inherited from the developer's .env (which the Makefile exports): a
	// stale name would not match InitForTest's and gincommon would panic.
	_ = os.Unsetenv("APP_NAME")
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
	defer pgPool.Close()

	redisC = redis.NewClient(&redis.Options{Addr: valkeyAddr})
	defer redisC.Close()
	cache = valkey.NewCache(redisC)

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
	metrics, err := observability.NewMetricsOn(prometheus.NewRegistry())
	if err != nil {
		fmt.Fprintln(os.Stderr, "build metrics:", err)
		return 1
	}

	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	catalogClient := catalogclient.NewClient(catalogSrv.URL, catalogSrv.Client(), cache, metrics, logger, tracer)

	// Stub roles catalog so the owner guard in ReplaceTenantRoleMappings fires
	// correctly (ADR-0009: guard compares by RoleID from gm:roles cache; without
	// a non-nil rolesCatalog the guard is a no-op and owner-only tests fail).
	// UUIDs must match those used by TestE2E_OnlyOwnerManagesOwnerMappings.
	rolesSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"roles":[` +
			`{"id":"00000001-0000-0000-0000-000000000001","name":"tenant_owner","display_name":"Tenant Owner","is_active":true,"is_assignable":true},` +
			`{"id":"00000001-0000-0000-0000-000000000002","name":"tenant_admin","display_name":"Tenant Admin","is_active":true,"is_assignable":true},` +
			`{"id":"00000001-0000-0000-0000-000000000003","name":"tender_admin","display_name":"Tender Admin","is_active":true,"is_assignable":true}` +
			`]}`))
	}))
	defer rolesSrv.Close()
	rolesCatalog := catalogclient.NewRolesClient(rolesSrv.URL, rolesSrv.Client(), cache, metrics, logger, tracer)

	groupMappingService := service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, postgres.NewGroupResolutionRepository(pgPool), cache, catalogClient, rolesCatalog, metrics, logger, tracer)

	router := httpadapter.NewRouter(groupMappingService, pgPool, cache, catalogClient, logger, tracer, nil, observability.TestBuildVersion, httpadapter.DocsConfig{Environment: "test"}, nil)
	// One handler spanning both listeners (public + internal GM-I1 port).
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") {
			router.InternalHandler().ServeHTTP(w, r)
			return
		}
		router.Handler().ServeHTTP(w, r)
	})

	return m.Run()
}
