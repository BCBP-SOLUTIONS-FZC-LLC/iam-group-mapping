package catalogclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// cacheAdapter is a minimal in-memory port.Cache stand-in, local to this
// test file so the catalogclient package can be exercised without
// depending on the real Valkey adapter. Only the departments region is
// exercised by these tests; the mappings region is unused stubs.
type cacheAdapter struct {
	departments []domain.DepartmentValidity
	hasDepts    bool
	setCalled   bool
	getErr      error
	setErr      error
}

func (f *cacheAdapter) GetDepartments(context.Context) ([]domain.DepartmentValidity, bool, error) {
	if f.getErr != nil {
		return nil, false, f.getErr
	}
	return f.departments, f.hasDepts, nil
}

func (f *cacheAdapter) SetDepartments(_ context.Context, d []domain.DepartmentValidity) error {
	f.setCalled = true
	if f.setErr != nil {
		return f.setErr
	}
	f.departments = d
	f.hasDepts = true
	return nil
}

func (f *cacheAdapter) GetMappings(context.Context, uuid.UUID) (domain.GroupResolution, bool, error) {
	return domain.GroupResolution{}, false, nil
}
func (f *cacheAdapter) SetMappings(context.Context, uuid.UUID, domain.GroupResolution) error {
	return nil
}
func (f *cacheAdapter) InvalidateMappings(context.Context, uuid.UUID) error { return nil }
func (f *cacheAdapter) InvalidateDepartments(context.Context) error         { return nil }
func (f *cacheAdapter) GetRoles(_ context.Context, _ uuid.UUID) ([]domain.CatalogRole, bool, error) {
	return nil, false, nil
}
func (f *cacheAdapter) SetRoles(_ context.Context, _ uuid.UUID, _ []domain.CatalogRole) error {
	return nil
}
func (f *cacheAdapter) InvalidateRoles(_ context.Context, _ uuid.UUID) error { return nil }
func (f *cacheAdapter) Ping(context.Context) error                           { return nil }

func newLogger() port.Logger { return nil }

func testMetrics(t *testing.T) *observability.Metrics {
	t.Helper()
	m, err := observability.NewMetricsOn(prometheus.NewRegistry())
	if err != nil {
		t.Fatalf("failed to build test metrics: %v", err)
	}
	return m
}

// departmentsBody encodes CAT-I1's exact wire shape:
// {"departments": [{"id","code","name","is_system","is_active","record_version"}], "as_of": "..."}.
func departmentsBody(depts ...map[string]any) map[string]any {
	return map[string]any{"departments": depts, "as_of": "2026-08-13T10:00:00Z"}
}

func TestValidateDepartments_CacheMissFetchesAndCaches(t *testing.T) {
	financeID, legacyID := uuid.New(), uuid.New()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.URL.Path != "/api/v1/internal/departments" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("x-user-id") != "iam-system" {
			t.Errorf("expected x-user-id: iam-system, got %q", r.Header.Get("x-user-id"))
		}
		if r.Header.Get("x-tenant-id") != uuid.Nil.String() {
			t.Errorf("expected x-tenant-id: %s, got %q", uuid.Nil.String(), r.Header.Get("x-tenant-id"))
		}
		if r.Header.Get("x-tenant-roles") != "iam-system" {
			t.Errorf("expected x-tenant-roles: iam-system, got %q", r.Header.Get("x-tenant-roles"))
		}
		_ = json.NewEncoder(w).Encode(departmentsBody(
			map[string]any{"id": financeID, "code": "FINANCE", "name": "Finance", "is_active": true},
			map[string]any{"id": legacyID, "code": "LEGACY", "name": "Legacy", "is_active": false},
		))
	}))
	defer srv.Close()

	cache := &cacheAdapter{}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	unknownID := uuid.New()
	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{financeID, legacyID, unknownID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 2 {
		t.Fatalf("expected 2 invalid departments (legacy inactive, unknown missing), got %v", invalid)
	}
	if atomic.LoadInt32(&requests) != 1 {
		t.Fatalf("expected exactly 1 HTTP request, got %d", requests)
	}
	if !cache.setCalled {
		t.Fatal("expected department cache to be populated after a miss")
	}
}

func TestValidateDepartments_CacheHitSkipsHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Fatal("catalog service should not be called on a warm cache")
	}))
	defer srv.Close()

	financeID := uuid.New()
	cache := &cacheAdapter{
		departments: []domain.DepartmentValidity{{ID: financeID, Code: "FINANCE", Active: true}},
		hasDepts:    true,
	}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{financeID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 0 {
		t.Fatalf("expected no invalid departments, got %v", invalid)
	}
}

func TestValidateDepartments_CatalogUnavailableAndCacheCold_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	cache := &cacheAdapter{}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	_, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()})
	if err == nil {
		t.Fatal("expected an error when the catalog service is unavailable and cache is cold")
	}
}

func TestValidateDepartments_CacheReadErrorFallsBackToHTTP(t *testing.T) {
	financeID := uuid.New()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		_ = json.NewEncoder(w).Encode(departmentsBody(map[string]any{"id": financeID, "code": "FINANCE", "name": "Finance", "is_active": true}))
	}))
	defer srv.Close()

	cache := &cacheAdapter{getErr: errors.New("valkey unreachable")}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{financeID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 0 {
		t.Fatalf("expected no invalid departments, got %v", invalid)
	}
	if atomic.LoadInt32(&requests) != 1 {
		t.Fatalf("expected the cache-read error to fall through to the catalog service, got %d requests", requests)
	}
}

func TestValidateDepartments_CacheWriteErrorIsNonFatal(t *testing.T) {
	financeID := uuid.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(departmentsBody(map[string]any{"id": financeID, "code": "FINANCE", "name": "Finance", "is_active": true}))
	}))
	defer srv.Close()

	cache := &cacheAdapter{setErr: errors.New("valkey unreachable")}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{financeID})
	if err != nil {
		t.Fatalf("expected a cache write failure to be logged, not returned: %v", err)
	}
	if len(invalid) != 0 {
		t.Fatalf("expected no invalid departments, got %v", invalid)
	}
	if !cache.setCalled {
		t.Fatal("expected SetDepartments to have been attempted")
	}
}

func TestFetchDepartments_MalformedResponseBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)

	_, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()})
	if err == nil {
		t.Fatal("expected an error for a malformed response body")
	}
}

func TestValidateDepartments_RequestFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	// Port 0 on loopback refuses immediately — httpClient.Do fails before
	// any response is read.
	client := catalogclient.NewClient("http://127.0.0.1:0", nil, &cacheAdapter{}, testMetrics(t), newLogger(), tracer)

	_, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()})
	if err == nil {
		t.Fatal("expected a request failure when the catalog service is unreachable")
	}
}

func TestNewClient_DefaultsHTTPClientWhenNil(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, nil, &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("unexpected error with the default HTTP client: %v", err)
	}
}

func TestPing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPing_ClientErrorStatusFails(t *testing.T) {
	// A 401/403/404 from /api/v1/internal/departments (auth or routing
	// misconfigured) means every GM-4 write would fail — not healthy.
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		tracer := nooptrace.NewTracerProvider().Tracer("test")
		client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
		if err := client.Ping(context.Background()); err == nil {
			t.Errorf("expected status %d to fail the ping", status)
		}
		srv.Close()
	}
}

func TestPing_RecentFetchAnswersWithoutIO(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	for range 3 {
		if err := client.Ping(context.Background()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if hits != 1 {
		t.Fatalf("expected one catalog fetch across three pings, got %d", hits)
	}
}

func TestPing_ServerErrorStatusFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected a 5xx status to fail the ping")
	}
}

func TestPing_RequestFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient("http://127.0.0.1:0", nil, &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected an error when the catalog service is unreachable")
	}
}

func TestValidateDepartments_RequestBuildFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	// A control character in the URL makes http.NewRequestWithContext
	// itself fail (net/url rejects it), before any network I/O happens.
	client := catalogclient.NewClient("http://example.com\x7f", nil, &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if _, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()}); err == nil {
		t.Fatal("expected an error building the request")
	}
}

// errCloseBody wraps a response body whose Close() always fails, so
// closeBody's warn-log branch can be exercised without a real broken
// connection.
type errCloseBody struct{ io.Reader }

func (errCloseBody) Close() error { return errors.New("close failed") }

type errCloseTransport struct{ inner http.RoundTripper }

func (t errCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = errCloseBody{resp.Body}
	return resp, nil
}

func TestPing_BodyCloseErrorIsLoggedNotFatal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	httpClient := &http.Client{Transport: errCloseTransport{inner: http.DefaultTransport}}
	client := catalogclient.NewClient(srv.URL, httpClient, &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("expected a body-close error to be logged, not returned: %v", err)
	}
}

func TestPing_RequestBuildFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient("http://example.com\x7f", nil, &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected an error building the request")
	}
}

// TestValidateDepartments_CachedRejectionRefetchesOnce guards the fix for
// false 422s: a department created after the 600s cache was populated must
// be accepted after one refetch, and the cache must be refreshed.
func TestValidateDepartments_CachedRejectionRefetchesOnce(t *testing.T) {
	newID := uuid.New()
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		_ = json.NewEncoder(w).Encode(departmentsBody(
			map[string]any{"id": newID, "code": "NEW", "name": "New", "is_active": true},
		))
	}))
	defer srv.Close()

	cache := &cacheAdapter{hasDepts: true, departments: []domain.DepartmentValidity{}}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{newID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 0 {
		t.Fatalf("expected the newly created department to validate after refetch, got invalid=%v", invalid)
	}
	if atomic.LoadInt32(&requests) != 1 || !cache.setCalled {
		t.Fatalf("expected exactly one refetch that repopulates the cache, got requests=%d setCalled=%v", requests, cache.setCalled)
	}
}

// TestValidateDepartments_RefetchFailureKeepsCachedVerdict verifies that a
// failing refetch neither errors the request nor changes the cached answer.
func TestValidateDepartments_RefetchFailureKeepsCachedVerdict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cache := &cacheAdapter{hasDepts: true, departments: []domain.DepartmentValidity{}}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	unknownID := uuid.New()
	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{unknownID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 1 || invalid[0] != unknownID {
		t.Fatalf("expected the cached rejection to stand, got %v", invalid)
	}
}

// TestValidateDepartments_OversizedResponseRejected verifies the response
// body limit: a body beyond it fails decoding instead of being buffered.
func TestValidateDepartments_OversizedResponseRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"departments":[`)
		chunk := `{"id":"00000000-0000-0000-0000-000000000000","code":"X","name":"padpadpadpadpadpadpadpadpadpadpadpad","is_active":true},`
		for written := 0; written < 9<<20; written += len(chunk) {
			_, _ = io.WriteString(w, chunk)
		}
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if _, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()}); err == nil {
		t.Fatal("expected an oversized catalog response to fail")
	}
}

// TestValidateDepartments_RefetchRateLimited verifies repeated GM-4 writes
// carrying an unknown department cost at most one refetch per interval.
func TestValidateDepartments_RefetchRateLimited(t *testing.T) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	cache := &cacheAdapter{hasDepts: true, departments: []domain.DepartmentValidity{}}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, testMetrics(t), newLogger(), tracer)

	for range 5 {
		invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()})
		if err != nil || len(invalid) != 1 {
			t.Fatalf("expected one invalid id and no error, got invalid=%v err=%v", invalid, err)
		}
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("expected exactly 1 refetch across 5 rejected writes, got %d", got)
	}
}

// TestValidateDepartments_CanceledCallerStopsWaiting verifies a caller
// whose context is canceled returns promptly instead of waiting out a slow
// shared fetch.
func TestValidateDepartments_CanceledCallerStopsWaiting(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()
	defer close(release)

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.ValidateDepartments(ctx, []uuid.UUID{uuid.New()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// TestPing_FailedFetchClearsFreshness: once a fetch fails (here a GM-4
// validation against a cold cache hitting a 403), Ping stops vouching for
// the Catalog Service on the strength of an older success.
func TestPing_FailedFetchClearsFreshness(t *testing.T) {
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	coldCache := &cacheAdapter{getErr: errors.New("valkey down")}
	client := catalogclient.NewClient(srv.URL, srv.Client(), coldCache, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	fail = true
	if _, err := client.ValidateDepartments(context.Background(), []uuid.UUID{uuid.New()}); err == nil {
		t.Fatal("expected validation to fail against a failing catalog with a cold cache")
	}
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected Ping to fail right after a failed catalog fetch")
	}
}

// TestValidateDepartments_ForwardsCallerTenantID verifies the CAT-GAP-008
// fix: when the HTTP adapter's callerTenantIDToContext middleware has stored
// the caller's real tenant ID in the context, it is forwarded as x-tenant-id
// instead of the uuid.Nil placeholder.
func TestValidateDepartments_ForwardsCallerTenantID(t *testing.T) {
	tenantID := uuid.New()
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("x-tenant-id")
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), nooptrace.NewTracerProvider().Tracer("test"))
	ctx := observability.WithCallerTenantID(context.Background(), tenantID.String())
	if _, err := client.ValidateDepartments(ctx, []uuid.UUID{uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if id := <-got; id != tenantID.String() {
		t.Fatalf("x-tenant-id = %q, want %s", id, tenantID)
	}
}

// The caller's x-request-id (bridged into the context by the HTTP adapter)
// is forwarded, like gincommon.PropagateHeaders does, so Catalog's logs
// correlate with this service's.
func TestValidateDepartments_ForwardsRequestID(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("x-request-id")
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), nooptrace.NewTracerProvider().Tracer("test"))
	ctx := observability.WithRequestID(context.Background(), "req-123")
	if _, err := client.ValidateDepartments(ctx, []uuid.UUID{uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if id := <-got; id != "req-123" {
		t.Fatalf("x-request-id = %q, want req-123", id)
	}
}
