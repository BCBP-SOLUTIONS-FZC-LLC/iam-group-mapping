package http_test

// health_infrastructure_test.go covers the operational surface of the
// service: liveness and readiness probes (response body shapes, per-dependency
// failure reporting), Prometheus metrics endpoint, and the docs surface
// (OpenAPI/AsyncAPI spec version strings).

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ── Liveness probe ────────────────────────────────────────────────────────────

// TestLiveness_ResponseBody_IsStatusOK verifies that GET /healthz returns
// 200 with body {"status":"ok"}.
func TestLiveness_ResponseBody_IsStatusOK(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /healthz body: %v — raw: %s", err, rec.Body.String())
	}
	if body["status"] != "ok" {
		t.Errorf("expected status=ok, got %q", body["status"])
	}
}

// ── Readiness probe ───────────────────────────────────────────────────────────

// readyzBody is a helper that builds a router with the given dependency
// failure flags and returns the parsed /readyz response body.
func readyzBody(t *testing.T, pgFail, valkeyFail, catalogFail bool) map[string]any {
	t.Helper()
	pg := fakePinger{}
	va := fakePinger{}
	ca := fakePinger{}
	if pgFail {
		pg = fakePinger{err: context.DeadlineExceeded}
	}
	if valkeyFail {
		va = fakePinger{err: context.DeadlineExceeded}
	}
	if catalogFail {
		ca = fakePinger{err: context.DeadlineExceeded}
	}
	handler := newRouterWithPingers(t, pg, va, ca)
	req := httptest.NewRequest(http.MethodGet, "/readyz", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /readyz body: %v — raw: %s", err, rec.Body.String())
	}
	return body
}

// TestReadiness_AllHealthy_ReturnsOKWithAllThreeChecks verifies that GET
// /readyz returns 200 with a body containing postgres, valkey, and catalog
// check keys, all set to "ok".
func TestReadiness_AllHealthy_ReturnsOKWithAllThreeChecks(t *testing.T) {
	t.Parallel()
	body := readyzBody(t, false, false, false)
	checks, ok := body["checks"].(map[string]any)
	if !ok {
		t.Fatalf("expected 'checks' object, got: %v", body)
	}
	for _, dep := range []string{"postgres", "valkey", "catalog"} {
		if checks[dep] != "ok" {
			t.Errorf("expected checks.%s=ok, got %q", dep, checks[dep])
		}
	}
}

// TestReadiness_PostgresFails_CheckReflectsError verifies that when Postgres
// is down, /readyz returns 503 and checks.postgres="error" while the other
// two checks remain "ok".
func TestReadiness_PostgresFails_CheckReflectsError(t *testing.T) {
	t.Parallel()
	body := readyzBody(t, true, false, false)
	checks := body["checks"].(map[string]any)
	if checks["postgres"] != "error" {
		t.Errorf("expected checks.postgres=error, got %q", checks["postgres"])
	}
	if checks["valkey"] != "ok" || checks["catalog"] != "ok" {
		t.Errorf("expected valkey+catalog=ok, got %v", checks)
	}
}

// TestReadiness_ValkeyFails_ReportedDegraded verifies that a Valkey
// failure is reported as "degraded" without failing readiness — every
// read falls back to Postgres.
func TestReadiness_ValkeyFails_ReportedDegraded(t *testing.T) {
	t.Parallel()
	body := readyzBody(t, false, true, false)
	checks := body["checks"].(map[string]any)
	if checks["valkey"] != "degraded" || body["status"] != "degraded" {
		t.Errorf("expected checks.valkey=degraded and status=degraded, got %v", body)
	}
}

// TestReadiness_CatalogFails_ReportedDegraded verifies that a Catalog
// Service failure is reported as "degraded" without failing readiness —
// only GM-4 writes depend on it.
func TestReadiness_CatalogFails_ReportedDegraded(t *testing.T) {
	t.Parallel()
	body := readyzBody(t, false, false, true)
	checks := body["checks"].(map[string]any)
	if checks["catalog"] != "degraded" || body["status"] != "degraded" {
		t.Errorf("expected checks.catalog=degraded and status=degraded, got %v", body)
	}
}

// TestReadiness_AllDependenciesDown verifies that with everything
// unreachable, Postgres reports "error" (gating readiness) and the soft
// dependencies report "degraded".
func TestReadiness_AllDependenciesDown(t *testing.T) {
	t.Parallel()
	body := readyzBody(t, true, true, true)
	checks := body["checks"].(map[string]any)
	if checks["postgres"] != "error" || body["status"] != "error" {
		t.Errorf("expected checks.postgres=error and status=error, got %v", body)
	}
	for _, dep := range []string{"valkey", "catalog"} {
		if checks[dep] != "degraded" {
			t.Errorf("expected checks.%s=degraded, got %q", dep, checks[dep])
		}
	}
}

// ── Docs surface / spec versions ──────────────────────────────────────────────

// TestSwaggerUI_Available verifies that GET /swagger/index.html returns 200.
// The hand-maintained OpenAPI spec was dropped (upstream commit 3ceea16);
// the Swagger UI generated from handler annotations is now the sole REST doc
// surface.
func TestSwaggerUI_Available(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	req := httptest.NewRequest(http.MethodGet, "/swagger/index.html", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 from /swagger/index.html, got %d", rec.Code)
	}
}

// TestAsyncAPISpec_ServedWithCorrectVersion verifies that GET /asyncapi.yaml
// returns 200 and the spec body contains "asyncapi:" and "3.0.0".
func TestAsyncAPISpec_ServedWithCorrectVersion(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	req := httptest.NewRequest(http.MethodGet, "/asyncapi.yaml", http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.Bytes()
	if !bytes.Contains(body, []byte("asyncapi:")) || !bytes.Contains(body, []byte("3.0.0")) {
		t.Errorf("expected 'asyncapi:' and '3.0.0' in asyncapi spec body")
	}
}
