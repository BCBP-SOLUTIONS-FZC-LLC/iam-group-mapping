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

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/catalogclient"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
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
func (f *cacheAdapter) InvalidateDepartments(context.Context) error         { return nil }
func (f *cacheAdapter) InvalidateMappings(context.Context, uuid.UUID) error { return nil }
func (f *cacheAdapter) GetDepartmentsStale(context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *cacheAdapter) SetDepartmentsStale(_ context.Context, _ []domain.DepartmentValidity) error {
	return nil
}
func (f *cacheAdapter) Ping(context.Context) error { return nil }

func newLogger() port.Logger { return nil }

func testMetrics(t *testing.T) *observability.Metrics {
	t.Helper()
	m, err := observability.NewMetricsOn(prometheus.NewRegistry(), "iam", "test")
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

func TestPing_ClientErrorStatusIsNotFailure(t *testing.T) {
	// A 4xx from /api/v1/internal/departments (e.g. auth misconfigured)
	// should not fail readiness — only >=500 does.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("expected a 4xx to be treated as healthy, got error: %v", err)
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

// Contract tests: verify that group-mapping's catalogclient is compatible with
// catalog-admin's actual CAT-I1 response shape. These tests act as a living
// contract between the two services — if catalog-admin changes its wire format
// in a breaking way, these tests will catch it before deployment.

// TestCatalogContract_ExtraFieldsAreIgnored verifies forward-compatibility:
// catalog-admin's DepartmentResponse includes is_system and record_version
// which group-mapping does not read. JSON decoding must silently ignore them
// so catalog-admin can add fields without requiring a coordinated deploy.
func TestCatalogContract_ExtraFieldsAreIgnored(t *testing.T) {
	deptID := uuid.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"departments": []map[string]any{{
				"id":             deptID,
				"code":           "FINANCE",
				"name":           "Finance",
				"is_active":      true,
				"is_system":      false,
				"record_version": 3,
			}},
			"as_of": "2026-09-15T10:00:00Z",
		})
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{deptID})
	if err != nil {
		t.Fatalf("extra fields in catalog-admin response must not cause an error: %v", err)
	}
	if len(invalid) != 0 {
		t.Fatalf("active department must be valid, got invalid: %v", invalid)
	}
}

// TestCatalogContract_InactiveDepartmentIsInvalid verifies that catalog-admin's
// soft-delete mechanism (is_active=false, never hard-deleted) is correctly
// enforced by GM-4 validation: a retired department must be treated as invalid.
func TestCatalogContract_InactiveDepartmentIsInvalid(t *testing.T) {
	retiredID := uuid.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"departments": []map[string]any{{
				"id":        retiredID,
				"code":      "LEGACY",
				"name":      "Legacy",
				"is_active": false,
				"is_system": false,
			}},
			"as_of": "2026-09-15T10:00:00Z",
		})
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{retiredID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 1 || invalid[0] != retiredID {
		t.Fatalf("retired department must be invalid, got: %v", invalid)
	}
}

// TestCatalogContract_UnknownDepartmentIsInvalid verifies that a department ID
// not present in the catalog response at all is treated as invalid — handles
// the case where a mapping references a department that no longer exists in
// catalog-admin (e.g. created in a different environment).
func TestCatalogContract_UnknownDepartmentIsInvalid(t *testing.T) {
	knownID, unknownID := uuid.New(), uuid.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"departments": []map[string]any{{
				"id": knownID, "code": "KNOWN", "name": "Known", "is_active": true,
			}},
			"as_of": "2026-09-15T10:00:00Z",
		})
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []uuid.UUID{knownID, unknownID})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(invalid) != 1 || invalid[0] != unknownID {
		t.Fatalf("unknown department must be invalid, got: %v", invalid)
	}
}

// TestCatalogContract_RequiredHeaders verifies that group-mapping sends
// exactly the headers catalog-admin's CAT-I1 RequireSystemRole middleware
// expects: x-user-id=iam-system, x-tenant-id=nil UUID, x-tenant-roles=iam-system.
func TestCatalogContract_RequiredHeaders(t *testing.T) {
	var missing []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-user-id") != "iam-system" {
			missing = append(missing, "x-user-id=iam-system")
		}
		if r.Header.Get("x-tenant-roles") != "iam-system" {
			missing = append(missing, "x-tenant-roles=iam-system")
		}
		if r.Header.Get("x-tenant-id") != "00000000-0000-0000-0000-000000000000" {
			missing = append(missing, "x-tenant-id=00000000-0000-0000-0000-000000000000")
		}
		_ = json.NewEncoder(w).Encode(departmentsBody())
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, testMetrics(t), newLogger(), tracer)
	if _, err := client.ValidateDepartments(context.Background(), nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(missing) > 0 {
		t.Fatalf("catalog-admin required headers not sent: %v", missing)
	}
}
