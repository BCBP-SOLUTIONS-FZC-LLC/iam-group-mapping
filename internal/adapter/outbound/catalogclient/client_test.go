package catalogclient_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/catalogclient"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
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
func (f *cacheAdapter) Ping(context.Context) error                          { return nil }

func newLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestValidateDepartments_CacheMissFetchesAndCaches(t *testing.T) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.URL.Path != "/internal/departments" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"code": "finance", "name": "Finance", "active": true},
			{"code": "legacy", "name": "Legacy", "active": false},
		})
	}))
	defer srv.Close()

	cache := &cacheAdapter{}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []string{"finance", "legacy", "unknown"})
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

	cache := &cacheAdapter{
		departments: []domain.DepartmentValidity{{Code: "finance", Active: true}},
		hasDepts:    true,
	}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []string{"finance"})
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
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, newLogger(), tracer)

	_, err := client.ValidateDepartments(context.Background(), []string{"finance"})
	if err == nil {
		t.Fatal("expected an error when the catalog service is unavailable and cache is cold")
	}
}

func TestValidateDepartments_CacheReadErrorFallsBackToHTTP(t *testing.T) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&requests, 1)
		_ = json.NewEncoder(w).Encode([]map[string]any{{"code": "finance", "name": "Finance", "active": true}})
	}))
	defer srv.Close()

	cache := &cacheAdapter{getErr: errors.New("valkey unreachable")}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []string{"finance"})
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"code": "finance", "name": "Finance", "active": true}})
	}))
	defer srv.Close()

	cache := &cacheAdapter{setErr: errors.New("valkey unreachable")}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), cache, newLogger(), tracer)

	invalid, err := client.ValidateDepartments(context.Background(), []string{"finance"})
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
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, newLogger(), tracer)

	_, err := client.ValidateDepartments(context.Background(), []string{"finance"})
	if err == nil {
		t.Fatal("expected an error for a malformed response body")
	}
}

func TestValidateDepartments_RequestFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	// Port 0 on loopback refuses immediately — httpClient.Do fails before
	// any response is read.
	client := catalogclient.NewClient("http://127.0.0.1:0", nil, &cacheAdapter{}, newLogger(), tracer)

	_, err := client.ValidateDepartments(context.Background(), []string{"finance"})
	if err == nil {
		t.Fatal("expected a request failure when the catalog service is unreachable")
	}
}

func TestNewClient_DefaultsHTTPClientWhenNil(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, nil, &cacheAdapter{}, newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("unexpected error with the default HTTP client: %v", err)
	}
}

func TestPing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPing_ClientErrorStatusIsNotFailure(t *testing.T) {
	// A 4xx from /internal/departments (e.g. auth misconfigured) should
	// not fail readiness — only >=500 does.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, newLogger(), tracer)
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
	client := catalogclient.NewClient(srv.URL, srv.Client(), &cacheAdapter{}, newLogger(), tracer)
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected a 5xx status to fail the ping")
	}
}

func TestPing_RequestFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient("http://127.0.0.1:0", nil, &cacheAdapter{}, newLogger(), tracer)
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected an error when the catalog service is unreachable")
	}
}

func TestValidateDepartments_RequestBuildFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	// A control character in the URL makes http.NewRequestWithContext
	// itself fail (net/url rejects it), before any network I/O happens.
	client := catalogclient.NewClient("http://example.com\x7f", nil, &cacheAdapter{}, newLogger(), tracer)
	if _, err := client.ValidateDepartments(context.Background(), []string{"finance"}); err == nil {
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
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	}))
	defer srv.Close()

	tracer := nooptrace.NewTracerProvider().Tracer("test")
	httpClient := &http.Client{Transport: errCloseTransport{inner: http.DefaultTransport}}
	client := catalogclient.NewClient(srv.URL, httpClient, &cacheAdapter{}, newLogger(), tracer)
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("expected a body-close error to be logged, not returned: %v", err)
	}
}

func TestPing_RequestBuildFailure(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	client := catalogclient.NewClient("http://example.com\x7f", nil, &cacheAdapter{}, newLogger(), tracer)
	if err := client.Ping(context.Background()); err == nil {
		t.Fatal("expected an error building the request")
	}
}
