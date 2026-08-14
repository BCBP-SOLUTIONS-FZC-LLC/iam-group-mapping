//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	noopmetric "go.opentelemetry.io/otel/metric/noop"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/postgres"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/valkey"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

func newTestService(t *testing.T, catalogSrv *httptest.Server) *service.GroupMappingService {
	t.Helper()
	deptRoleRepo := postgres.NewGroupDeptRoleRepository(pgPool)
	tenantRoleRepo := postgres.NewGroupTenantRoleRepository(pgPool)
	deptRepo := postgres.NewGroupDeptRepository(pgPool)
	cache := valkey.NewCache(redisC)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	metrics, err := observability.NewMetrics(noopmetric.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatalf("metrics: %v", err)
	}
	catalog := catalogclient.NewClient(catalogSrv.URL, catalogSrv.Client(), cache, logger, tracer)
	return service.NewGroupMappingService(deptRoleRepo, tenantRoleRepo, deptRepo, cache, catalog, metrics, logger, tracer)
}

func TestService_ReplaceDeptMappings_ValidatesAgainstRealCatalogService(t *testing.T) {
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"code": "finance", "name": "Finance", "active": true},
		})
	}))
	defer catalogSrv.Close()

	svc := newTestService(t, catalogSrv)
	ctx := context.Background()
	tenantID := uuid.New()

	_, err := svc.ReplaceDeptMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{GroupName: "eng", Department: "not-in-catalog"},
	})
	code, ok := domain.CodeOf(err)
	if !ok || code != domain.ErrCodeDepartmentNotInCatalog {
		t.Fatalf("expected department_not_in_catalog, got %v", err)
	}

	result, err := svc.ReplaceDeptMappings(ctx, tenantID, []domain.GroupDeptMapping{
		{GroupName: "finance-team", Department: "finance"},
	})
	if err != nil {
		t.Fatalf("unexpected error for a valid department: %v", err)
	}
	if len(result) != 1 {
		t.Fatalf("expected 1 mapping, got %d", len(result))
	}
}

func TestService_ReplaceMappings_InvalidatesRealCache(t *testing.T) {
	catalogSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	}))
	defer catalogSrv.Close()

	svc := newTestService(t, catalogSrv)
	ctx := context.Background()
	tenantID := uuid.New()

	// Warm the cache via a resolution call against an empty tenant.
	if _, err := svc.ResolveGroups(ctx, tenantID, []string{"anything"}); err != nil {
		t.Fatalf("warm cache: %v", err)
	}

	cache := valkey.NewCache(redisC)
	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || !hit {
		t.Fatalf("expected cache to be warm before write, hit=%v err=%v", hit, err)
	}

	if _, err := svc.ReplaceDeptRoleMappings(ctx, tenantID, []domain.GroupDeptRoleMapping{
		{GroupName: "reviewers", Department: "finance", DeptRole: domain.Reviewer},
	}); err != nil {
		t.Fatalf("replace dept role mappings: %v", err)
	}

	if _, hit, err := cache.GetMappings(ctx, tenantID); err != nil || hit {
		t.Fatalf("expected cache to be invalidated after write, hit=%v err=%v", hit, err)
	}
}
