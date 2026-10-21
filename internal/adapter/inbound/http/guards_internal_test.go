package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// testContext is a bare gin context with no gateway RequestContext — what
// a route would see if gincommon.ProtectedMiddlewares were ever missing
// from in front of these guards.
func testContext() (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/tenants/x/group-mappings/departments", http.NoBody)
	return c, rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		ErrorCode string `json:"errorCode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	return body.ErrorCode
}

func TestResolveServiceName(t *testing.T) {
	t.Setenv("APP_NAME", "")
	if got := resolveServiceName(); got != serviceName {
		t.Fatalf("without APP_NAME: got %q, want %q", got, serviceName)
	}
	t.Setenv("APP_NAME", "group-mapping-cell-2")
	if got := resolveServiceName(); got != "group-mapping-cell-2" {
		t.Fatalf("with APP_NAME: got %q, want the override", got)
	}
}

// Both identity guards fail closed (401) when there is no gateway-verified
// RequestContext at all, and never call the next handler.
func TestIdentityGuards_NoRequestContextIsUnauthorized(t *testing.T) {
	for name, guard := range map[string]gin.HandlerFunc{
		"requireRoles":     requireRoles("tenant_admin"),
		"requireOwnTenant": requireOwnTenant(),
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := testContext()
			guard(c)
			if rec.Code != http.StatusUnauthorized || errorCode(t, rec) != "UNAUTHORIZED" {
				t.Fatalf("got %d %s, want 401 UNAUTHORIZED", rec.Code, rec.Body.String())
			}
			if !c.IsAborted() {
				t.Fatal("the chain must be aborted")
			}
		})
	}
}

// Without a RequestContext the actor is the zero Actor: no user, no roles,
// so no tenant_owner rights.
func TestActorFrom_NoRequestContextIsZeroActor(t *testing.T) {
	c, _ := testContext()
	if a := actorFrom(c); a.UserID != "" || len(a.Roles) != 0 {
		t.Fatalf("got %+v, want the zero Actor", a)
	}
}

type countingPinger struct {
	calls int
	err   error
}

func (p *countingPinger) Ping(context.Context) error { p.calls++; return p.err }

// A soft check cut short by the probe's own deadline reports what it saw
// but does not cache it, so the next probe pings again.
func TestSoftCheck_CanceledProbeIsNotCached(t *testing.T) {
	var s softCheck
	p := &countingPinger{err: errors.New("cut short")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := s.status(ctx, p); got != statusOf(false) {
		t.Fatalf("canceled probe: got %q, want %q", got, statusOf(false))
	}
	if !s.at.IsZero() {
		t.Fatal("a canceled probe's result must not be cached")
	}

	p.err = nil
	if got := s.status(context.Background(), p); got != statusOf(true) {
		t.Fatalf("live probe: got %q, want %q", got, statusOf(true))
	}
	if got := s.status(context.Background(), p); got != statusOf(true) || p.calls != 2 {
		t.Fatalf("cached probe: got %q after %d pings, want %q after 2", got, p.calls, statusOf(true))
	}
}

// If the embedded AsyncAPI spec could not be parsed, /asyncapi answers a
// JSON 500 instead of rendering a broken page.
func TestAsyncAPICatalog_SpecUnavailable(t *testing.T) {
	_, _ = loadAsyncSpec() // run the once so the overrides below stick
	savedVal, savedErr := asyncSpecVal, asyncSpecErr
	defer func() { asyncSpecVal, asyncSpecErr = savedVal, savedErr }()
	asyncSpecVal, asyncSpecErr = nil, errors.New("bad spec")

	c, rec := testContext()
	(&asyncAPICatalogHandler{environment: "test"}).handle(c)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", rec.Code)
	}
	var body struct {
		ErrorCode string `json:"errorCode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.ErrorCode != "INTERNAL_ERROR" {
		t.Fatalf("got %q (%v), want errorCode INTERNAL_ERROR", rec.Body.String(), err)
	}
}
