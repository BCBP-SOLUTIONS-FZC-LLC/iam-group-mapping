package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// fakeService is an in-memory port.GroupMappingService stand-in used only
// by these handler-level tests.
type fakeService struct {
	deptRoleMappings   []domain.GroupDeptRoleMapping
	deptMappings       []domain.GroupDeptMapping
	tenantRoleMappings []domain.GroupTenantRoleMapping
	resolution         domain.GroupResolution
	err                error
}

func (f *fakeService) GetDeptRoleMappings(context.Context, uuid.UUID) ([]domain.GroupDeptRoleMapping, error) {
	return f.deptRoleMappings, f.err
}
func (f *fakeService) ReplaceDeptRoleMappings(_ context.Context, _ uuid.UUID, _ domain.Actor, desired []domain.GroupDeptRoleMapping) ([]domain.GroupDeptRoleMapping, error) {
	if f.err != nil {
		return nil, f.err
	}
	return desired, nil
}
func (f *fakeService) GetDeptMappings(context.Context, uuid.UUID) ([]domain.GroupDeptMapping, error) {
	return f.deptMappings, f.err
}
func (f *fakeService) ReplaceDeptMappings(_ context.Context, _ uuid.UUID, _ domain.Actor, desired []domain.GroupDeptMapping) ([]domain.GroupDeptMapping, error) {
	if f.err != nil {
		return nil, f.err
	}
	return desired, nil
}
func (f *fakeService) GetTenantRoleMappings(context.Context, uuid.UUID) ([]domain.GroupTenantRoleMapping, error) {
	return f.tenantRoleMappings, f.err
}
func (f *fakeService) ReplaceTenantRoleMappings(_ context.Context, _ uuid.UUID, _ domain.Actor, desired []domain.GroupTenantRoleMapping) ([]domain.GroupTenantRoleMapping, error) {
	if f.err != nil {
		return nil, f.err
	}
	return desired, nil
}
func (f *fakeService) ResolveGroups(context.Context, uuid.UUID, []string) (domain.GroupResolution, error) {
	return f.resolution, f.err
}

type fakePinger struct{ err error }

func (p fakePinger) Ping(context.Context) error { return p.err }

func newTestRouter(t *testing.T, svc *fakeService) http.Handler {
	t.Helper()
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(svc, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)
	return bothListeners(router)
}

// bothListeners routes /internal/* to the internal handler and everything
// else to the public one — what a caller sees across the two ports.
func bothListeners(router *httpadapter.Router) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/") {
			router.InternalHandler().ServeHTTP(w, r)
			return
		}
		router.Handler().ServeHTTP(w, r)
	})
}

// TestRouter_ListenersAreSeparated asserts GM-I1 is unreachable on the
// public port and the tenant-admin API unreachable on the internal port —
// the split a NetworkPolicy relies on to keep internal callers from forging
// tenant-admin identity headers.
func TestRouter_ListenersAreSeparated(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)
	tenant := uuid.New().String()

	req := httptest.NewRequest(http.MethodPost, "/internal/tenants/"+tenant+"/group-resolution", strings.NewReader(`{"groups":["g"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("public handler must not serve GM-I1, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+tenant+"/group-mappings/tenant-roles", http.NoBody)
	req.Header.Set("X-Tenant-Id", tenant)
	req.Header.Set("X-User-Id", uuid.New().String())
	req.Header.Set("X-Tenant-Roles", "tenant_owner")
	rec = httptest.NewRecorder()
	router.InternalHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("internal handler must not serve the tenant-admin API, got %d", rec.Code)
	}

	for _, path := range []string{"/healthz", "/readyz"} {
		rec = httptest.NewRecorder()
		router.InternalHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("internal handler must not serve %s, got %d", path, rec.Code)
		}
	}
}

// doRequest issues a request as an already-authenticated caller (the
// gateway has set X-Tenant-Id) with the given comma-separated roles. Pass
// roles == "" to simulate an authenticated caller with no roles at all
// (used to assert 403, as opposed to no X-Tenant-Id at all, which asserts
// 401).
func doRequest(t *testing.T, handler http.Handler, method, path string, body any, tenantID uuid.UUID, roles string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	// gincommon.ProtectedMiddlewares (applied only to the public tenant-admin
	// group, see router.go) requires both x-user-id and x-tenant-id to be
	// present even for an authenticated-but-roleless caller (the 403 case);
	// only doUnauthenticatedRequest below omits every identity header.
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	if roles != "" {
		req.Header.Set("X-Tenant-Roles", roles)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// doUnauthenticatedRequest issues a request with no gateway-set identity
// headers at all, to assert 401 behavior.
func doUnauthenticatedRequest(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// doUnauthenticatedRequestWithBody is doUnauthenticatedRequest for routes
// that expect a JSON body, such as the internal, mTLS-only GM-I1 endpoint.
func doUnauthenticatedRequestWithBody(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestGetDeptRoleMappings_RequiresRole(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New()

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without a role header, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGetDeptRoleMappings_RequiresTenantIdentity(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New()

	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with no gateway identity headers at all, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestGetDeptRoleMappings_RejectsCrossTenantAccess proves the fix for the
// cross-tenant authorization gap: an authenticated tenant_admin for one
// tenant must not be able to read another tenant's mappings just by
// putting a different tenant id in the URL. RLS alone can't catch this —
// it faithfully scopes to whatever tenant id it's given; the application
// layer (requireOwnTenant) has to be the one that refuses to hand it the
// wrong one.
func TestGetDeptRoleMappings_RejectsCrossTenantAccess(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	callerTenantID := uuid.New()
	targetTenantID := uuid.New() // deliberately different from the caller's own tenant

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+targetTenantID.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", callerTenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when the caller's own tenant does not match the path tenant, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestPutDeptRoleMappings_RejectsCrossTenantWrite is the write-path sibling
// of the read-path test above — the more consequential half of the
// original gap, since it let a tenant_admin overwrite another tenant's
// mappings outright.
func TestPutDeptRoleMappings_RejectsCrossTenantWrite(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	callerTenantID := uuid.New()
	targetTenantID := uuid.New()

	body, err := json.Marshal(httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "attacker-group", RoleCode: "approver"}},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+targetTenantID.String()+"/group-mappings/department-roles", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", callerTenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when writing to a tenant other than the caller's own, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestPutDeptRoleMappings_RejectsNonJSONContentType covers
// requireJSONContentType: gin's own ShouldBindJSON never checks
// Content-Type, so without this middleware a text/plain-declared body
// would still bind successfully as long as it happened to parse as JSON.
func TestPutDeptRoleMappings_RejectsNonJSONContentType(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New()

	body, err := json.Marshal(httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "reviewers", RoleCode: "approver"}},
	})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", bytes.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for a non-application/json Content-Type, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestResolveGroups_RejectsNonJSONContentType covers the same
// requireJSONContentType check on GM-I1, which has no identity headers
// at all (mesh-only) but still declares a JSON body.
func TestResolveGroups_RejectsNonJSONContentType(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New()

	body, err := json.Marshal(httpadapter.GroupResolutionRequest{Groups: []string{"reviewers"}})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", bytes.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for a non-application/json Content-Type, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestGetDeptRoleMappings_AllowsMissingContentTypeOnGET confirms
// requireJSONContentType only gates POST/PUT/PATCH — a GET with no body
// and no Content-Type must never be rejected.
func TestGetDeptRoleMappings_AllowsMissingContentTypeOnGET(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for a GET with no Content-Type, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestGetDeptRoleMappings_RejectsMalformedTenantIdentity covers the
// defensive branch in requireOwnTenant: a gateway that forwards a
// non-UUID x-tenant-id is a misconfiguration, not a client error, and
// must be denied rather than guessed at.
func TestGetDeptRoleMappings_RejectsMalformedTenantIdentity(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	targetTenantID := uuid.New()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+targetTenantID.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", "not-a-uuid")
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for a non-UUID x-tenant-id, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGetDeptRoleMappings_Success(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{
		deptRoleMappings: []domain.GroupDeptRoleMapping{
			{Base: domain.Base{ID: uuid.New(), TenantID: tenantID}, KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer},
		},
	})

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp httpadapter.DeptRoleMappingListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "reviewers" {
		t.Fatalf("unexpected response body: %+v", resp)
	}
}

func TestGetDeptRoleMappings_EmptyReturnsEmptyArrayNotNull(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{deptRoleMappings: []domain.GroupDeptRoleMapping{}})

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "tenant_owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("null")) {
		t.Fatalf("expected empty array, got null in response: %s", rec.Body.String())
	}
}

// TestPutTenantRoleMappings_ServiceRejectsNonAssignableRole tests that when
// the service returns ErrInvalidRole (e.g. the role is non-assignable per
// Catalog), the handler maps it to 400 INVALID_ROLE. Member-role rejection
// is now a service-layer concern (ADR-0009); the HTTP layer passes through
// any valid UUID role_id and lets the service validate assignability.
func TestPutTenantRoleMappings_ServiceRejectsNonAssignableRole(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: domain.ErrInvalidRole})

	body := httpadapter.TenantRoleMappingListRequest{
		Mappings: []httpadapter.TenantRoleMappingInput{{KeycloakGroupName: "everyone", RoleID: "00000001-0000-0000-0000-000000000004"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp gincommonErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error response: %v", err)
	}
	if errResp.ErrorCode != "INVALID_ROLE" {
		t.Fatalf("expected INVALID_ROLE, got %q", errResp.ErrorCode)
	}
}

func TestPutDeptRoleMappings_InvalidDeptRole(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	body := httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "x", RoleCode: "ceo"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", body, tenantID, "tenant_owner")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptMappings_DepartmentNotInCatalog(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: domain.ErrDepartmentNotInCatalog})

	body := httpadapter.DeptMappingListRequest{
		Mappings: []httpadapter.DeptMappingInput{{KeycloakGroupName: "eng", DepartmentID: uuid.New().String()}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptMappings_CatalogUnavailable(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: domain.ErrCatalogUnavailable})

	body := httpadapter.DeptMappingListRequest{
		Mappings: []httpadapter.DeptMappingInput{{KeycloakGroupName: "eng", DepartmentID: uuid.New().String()}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestResolveGroups_NoRoleRequired(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})

	body := httpadapter.GroupResolutionRequest{Groups: []string{"senior-engineers", "Tender-Admins"}}
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 without any identity headers at all (internal, mTLS-only endpoint), got %d: %s", rec.Code, rec.Body.String())
	}

	var resp httpadapter.GroupResolutionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.DeptMappings == nil || resp.DeptRoleMappings == nil || resp.TenantRoleMappings == nil {
		t.Fatalf("expected all three arrays to be non-nil, got %+v", resp)
	}
}

func newRouterWithPingers(t *testing.T, postgres, cache, catalog Pinger) http.Handler {
	t.Helper()
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, postgres, cache, catalog, nil, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)
	return router.Handler()
}

type Pinger = httpadapter.Pinger

func TestReadyz_ValkeyDown_StaysReady(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{err: context.DeadlineExceeded}, fakePinger{}, nil, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)

	rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 (degraded) when only valkey is down, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestReadyz_AllDependenciesHealthy(t *testing.T) {
	handler := newRouterWithPingers(t, fakePinger{}, fakePinger{}, fakePinger{})
	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when every dependency is healthy, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestReadyz_PostgresDown(t *testing.T) {
	handler := newRouterWithPingers(t, fakePinger{err: context.DeadlineExceeded}, fakePinger{}, fakePinger{})
	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when postgres is down, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestReadyz_CatalogDown_StaysReady guards the fix for a Catalog outage
// pulling every pod out of the Service — GM-I1 must keep serving.
func TestReadyz_CatalogDown_StaysReady(t *testing.T) {
	handler := newRouterWithPingers(t, fakePinger{}, fakePinger{}, fakePinger{err: context.DeadlineExceeded})
	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/readyz")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 (degraded) when only the catalog service is down, got %d: %s", rec.Code, rec.Body.String())
	}
}

// /healthz fails while the platform-audit runner is stalled (liveness) and
// recovers with it; /readyz never looks at it.
func TestHealthz_FollowsTheAuditRunner(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	stalled := errors.New("auditoutbox: runner heartbeat is 2m old")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, nil, "test-version",
		httpadapter.DocsConfig{Environment: "test"}, func() error { return stalled })
	if rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, "/healthz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 while the runner is stalled, got %d", rec.Code)
	}
	if rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("the runner must not gate readiness, got %d", rec.Code)
	}
	stalled = nil
	if rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 once the runner is alive, got %d", rec.Code)
	}
}

func TestHealthz_AlwaysOk(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestGetDeptMappings_Success(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{
		deptMappings: []domain.GroupDeptMapping{
			{Base: domain.Base{ID: uuid.New(), TenantID: tenantID}, KeycloakGroupName: "finance-team", DepartmentID: uuid.New()},
		},
	})

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp httpadapter.DeptMappingListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "finance-team" {
		t.Fatalf("unexpected response body: %+v", resp)
	}
}

func TestPutDeptMappings_Success(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	body := httpadapter.DeptMappingListRequest{
		Mappings: []httpadapter.DeptMappingInput{{KeycloakGroupName: "eng", DepartmentID: uuid.New().String()}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp httpadapter.DeptMappingListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "eng" {
		t.Fatalf("unexpected response body: %+v", resp)
	}
}

func TestPutDeptRoleMappings_Success(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	body := httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "reviewers", RoleCode: "reviewer"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", body, tenantID, "tenant_owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp httpadapter.DeptRoleMappingListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "reviewers" {
		t.Fatalf("unexpected response body: %+v", resp)
	}
}

func TestGetTenantRoleMappings_Success(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{
		tenantRoleMappings: []domain.GroupTenantRoleMapping{
			{Base: domain.Base{ID: uuid.New(), TenantID: tenantID}, KeycloakGroupName: "owners", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000001"), RoleName: domain.TenantOwnerRoleName},
		},
	})

	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp httpadapter.TenantRoleMappingListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "owners" {
		t.Fatalf("unexpected response body: %+v", resp)
	}
}

func TestPutTenantRoleMappings_Success(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	body := httpadapter.TenantRoleMappingListRequest{
		Mappings: []httpadapter.TenantRoleMappingInput{{KeycloakGroupName: "owners", RoleID: "00000001-0000-0000-0000-000000000001"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", body, tenantID, "tenant_owner")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp httpadapter.TenantRoleMappingListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "owners" {
		t.Fatalf("unexpected response body: %+v", resp)
	}
}

func TestPutTenantRoleMappings_InvalidRoleID(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	body := httpadapter.TenantRoleMappingListRequest{
		Mappings: []httpadapter.TenantRoleMappingInput{{KeycloakGroupName: "everyone", RoleID: "not-a-uuid"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestParseTenantID_InvalidUUID(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/not-a-uuid/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an invalid tenant id path param, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp gincommonErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error response: %v", err)
	}
	if errResp.ErrorCode != "INVALID_REQUEST" {
		t.Fatalf("expected INVALID_REQUEST, got %q", errResp.ErrorCode)
	}
}

func TestPutDeptRoleMappings_MalformedJSONBody(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})

	req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", bytes.NewReader([]byte("{not valid json")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a malformed JSON body, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestUnmatchedRoute_Returns404(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/this/route/does/not/exist")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestDocsSurface_DisabledInProductionByDefault(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "production"}, nil)

	for _, path := range []string{"/", "/docs", "/asyncapi", "/asyncapi.yaml", "/swagger/index.html"} {
		rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected %s to be unregistered (404) when docs are disabled in production, got %d", path, rec.Code)
		}
	}
}

func TestDocsSurface_EnabledInProductionViaFlag(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "production", Enabled: true}, nil)

	rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with DocsConfig.Enabled=true even in production, got %d", rec.Code)
	}
}

func TestDocsSurface_AuthTokenRequiredInProduction(t *testing.T) {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, nil, "test-version", httpadapter.DocsConfig{
		Environment: "production", Enabled: true, AuthToken: "s3cr3t",
	}, nil)

	rec := doUnauthenticatedRequest(router.Handler(), http.MethodGet, "/")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without the bearer token, got %d: %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	req.Header.Set("Authorization", "Bearer s3cr3t")
	rec2 := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with the correct bearer token, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestDocsLandingPage(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	for _, path := range []string{"/", "/docs"} {
		rec := doUnauthenticatedRequest(handler, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("group-mapping-jit-config")) {
			t.Fatalf("%s: expected the landing page body, got %s", path, rec.Body.String())
		}
	}
}

func TestRawSpecs_ServedVerbatim(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})

	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/asyncapi.yaml")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("asyncapi:")) {
		t.Fatalf("expected the raw AsyncAPI spec, got %d: %s", rec.Code, rec.Body.String())
	}

	// The REST contract has no hand-maintained raw spec anymore — the
	// generated Swagger UI at /swagger is the only REST API doc surface.
	rec = doUnauthenticatedRequest(handler, http.MethodGet, "/openapi.yaml")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected /openapi.yaml to be unregistered, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAsyncAPICatalog_Renders(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/asyncapi")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("TenantMembershipsPurged")) {
		t.Fatalf("expected the catalog page to mention TenantMembershipsPurged, got %s", rec.Body.String())
	}
}

func TestGetDeptRoleMappings_ServiceError(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: errors.New("db exploded")})
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for a non-domain service error, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGetDeptRoleMappings_DBUnavailable(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: domain.ErrDBUnavailable})
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for db_unavailable, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp gincommonErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error response: %v", err)
	}
	if errResp.ErrorCode != "DB_UNAVAILABLE" {
		t.Fatalf("expected DB_UNAVAILABLE, got %q", errResp.ErrorCode)
	}
}

func TestGetDeptMappings_ServiceError(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: errors.New("db exploded")})
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGetTenantRoleMappings_ServiceError(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: errors.New("db exploded")})
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", nil, tenantID, "tenant_admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestResolveGroups_MalformedJSONBody(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	req := httptest.NewRequest(http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", bytes.NewReader([]byte("{not valid")))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestResolveGroups_ServiceError(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: errors.New("db exploded")})
	body := httpadapter.GroupResolutionRequest{Groups: []string{"anyone"}}
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost, "/internal/tenants/"+tenantID.String()+"/group-resolution", body)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptMappings_BlankGroupNameRejectedBeforeServiceCall(t *testing.T) {
	tenantID := uuid.New()
	// If the domain-level Validate() error weren't checked before calling
	// the service, this fakeService (err: nil) would happily "succeed" —
	// asserting 400 here proves fromDeptMappingInput's own validation ran.
	handler := newTestRouter(t, &fakeService{})
	body := httpadapter.DeptMappingListRequest{
		Mappings: []httpadapter.DeptMappingInput{{KeycloakGroupName: "  ", DepartmentID: uuid.New().String()}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a blank keycloak_group_name, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptMappings_InvalidDepartmentIDRejectedBeforeServiceCall(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	body := httpadapter.DeptMappingListRequest{
		Mappings: []httpadapter.DeptMappingInput{{KeycloakGroupName: "eng", DepartmentID: "not-a-uuid"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a malformed department_id, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutTenantRoleMappings_BlankGroupNameRejectedBeforeServiceCall(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	body := httpadapter.TenantRoleMappingListRequest{
		Mappings: []httpadapter.TenantRoleMappingInput{{KeycloakGroupName: "  ", RoleID: "00000001-0000-0000-0000-000000000002"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a blank keycloak_group_name, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptRoleMappings_ServiceError(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: errors.New("db exploded")})
	body := httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "x", RoleCode: "reviewer"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestInvalidTenantID_AcrossEveryRoute(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New() // used only for the X-Tenant-Id auth header; the path param is deliberately bogus

	cases := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPut, "/api/v1/tenants/not-a-uuid/group-mappings/department-roles", httpadapter.DeptRoleMappingListRequest{}},
		{http.MethodGet, "/api/v1/tenants/not-a-uuid/group-mappings/departments", nil},
		{http.MethodPut, "/api/v1/tenants/not-a-uuid/group-mappings/departments", httpadapter.DeptMappingListRequest{}},
		{http.MethodPut, "/api/v1/tenants/not-a-uuid/group-mappings/tenant-roles", httpadapter.TenantRoleMappingListRequest{}},
		{http.MethodGet, "/api/v1/tenants/not-a-uuid/group-mappings/tenant-roles", nil},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := doRequest(t, handler, tc.method, tc.path, tc.body, tenantID, "tenant_admin")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	// GM-I1 has no RBAC, so exercise it unauthenticated.
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost, "/internal/tenants/not-a-uuid/group-resolution", httpadapter.GroupResolutionRequest{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptMappings_MalformedJSONBody(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/departments", bytes.NewReader([]byte("{not valid")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutTenantRoleMappings_MalformedJSONBody(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", bytes.NewReader([]byte("{not valid")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutTenantRoleMappings_ServiceError(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{err: errors.New("db exploded")})
	body := httpadapter.TenantRoleMappingListRequest{
		Mappings: []httpadapter.TenantRoleMappingInput{{KeycloakGroupName: "owners", RoleID: "00000001-0000-0000-0000-000000000001"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/tenant-roles", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestPutDeptRoleMappings_BlankGroupNameRejectedBeforeServiceCall(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	body := httpadapter.DeptRoleMappingListRequest{
		Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "  ", RoleCode: "reviewer"}},
	}
	rec := doRequest(t, handler, http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", body, tenantID, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a blank keycloak_group_name, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSwaggerUI_ThemeAndInitializerAndFallthrough(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})

	rec := doUnauthenticatedRequest(handler, http.MethodGet, "/swagger/index.css")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("swagger-ui")) {
		t.Fatalf("expected the BCBP theme CSS, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doUnauthenticatedRequest(handler, http.MethodGet, "/swagger/swagger-initializer.js")
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("SwaggerUIBundle")) {
		t.Fatalf("expected the initializer JS, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doUnauthenticatedRequest(handler, http.MethodGet, "/swagger/index.html")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected the stock gin-swagger index page to fall through, got %d: %s", rec.Code, rec.Body.String())
	}
}

type gincommonErrorResponse struct {
	Detail    string `json:"detail"`
	ErrorCode string `json:"errorCode"`
	Status    int    `json:"status"`
	TraceID   string `json:"traceId"`
}

// TestRouter_CanceledRequestAnswers499: a client-canceled request is not a
// server failure — 499 client_closed_request, never a 500.
func TestRouter_CanceledRequestAnswers499(t *testing.T) {
	handler := newTestRouter(t, &fakeService{err: fmt.Errorf("query: %w", context.Canceled)})
	tenant := uuid.New()
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/group-mappings/tenant-roles", nil, tenant, "tenant_admin")
	if rec.Code != 499 {
		t.Fatalf("expected 499, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"errorCode":"CLIENT_CLOSED_REQUEST"`) {
		t.Fatalf("expected CLIENT_CLOSED_REQUEST, got %s", rec.Body.String())
	}
}

// TestRouter_DeadlineIsTimeoutNot499: an expired deadline is a server-side
// timeout (503), not a client cancellation.
func TestRouter_DeadlineIsTimeoutNot499(t *testing.T) {
	handler := newTestRouter(t, &fakeService{err: fmt.Errorf("query: %w", context.DeadlineExceeded)})
	tenant := uuid.New()
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/group-mappings/tenant-roles", nil, tenant, "tenant_admin")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
}

// A handler that answers 503 request_timeout itself is counted in
// iam_group_mapping_request_timeouts_total by route template: gincommon's
// platform_http_request_timeouts_total only counts timeouts no handler
// answered, which never happens here.
func TestRouter_HandlerTimeoutIsCounted(t *testing.T) {
	// Building a router sets gincommon's metrics identity (this package's
	// "test-version"), which NewMetricsOn needs.
	_ = newTestRouter(t, &fakeService{})
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	svc := &fakeService{err: domain.NewError(domain.ErrCodeTimeout, "request timed out")}
	router := httpadapter.NewRouter(svc, fakePinger{}, fakePinger{}, fakePinger{}, nil, tracer, metrics, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)

	tenant := uuid.New()
	rec := doRequest(t, bothListeners(router), http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/group-mappings/departments", nil, tenant, "tenant_admin")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	counts := map[string]float64{}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "iam_group_mapping_request_timeouts_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "route" {
					counts[l.GetValue()] = m.GetCounter().GetValue()
				}
			}
		}
	}
	if got := counts["/api/v1/tenants/:id/group-mappings/departments"]; got != 1 {
		t.Fatalf("timeout counter for the route = %v, want 1 (all series: %v)", got, counts)
	}
	if _, ok := counts["/internal/tenants/:id/group-resolution"]; !ok {
		t.Fatal("every API route's series must be pre-initialized at 0")
	}
}

// warnRecorder keeps every Warn message, for the audit-log assertion.
type warnRecorder struct{ warns []string }

func (*warnRecorder) Debug(string, map[string]any)        {}
func (*warnRecorder) Info(string, map[string]any)         {}
func (l *warnRecorder) Warn(msg string, _ map[string]any) { l.warns = append(l.warns, msg) }
func (*warnRecorder) Error(string, map[string]any)        {}

// ProtectedMiddlewares writes gincommon's audit entry for every rejected
// request only when it is given a logger (it is a silent no-op without one).
func TestRouter_RejectedRequestIsAuditLogged(t *testing.T) {
	log := &warnRecorder{}
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	router := httpadapter.NewRouter(&fakeService{}, fakePinger{}, fakePinger{}, fakePinger{}, log, tracer, nil, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)

	tenant := uuid.New()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/group-mappings/departments", http.NoBody)
	rec := httptest.NewRecorder()
	router.Handler().ServeHTTP(rec, req) // no identity headers
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	for _, m := range log.warns {
		if m == "auth: request rejected" {
			return
		}
	}
	t.Fatalf("no \"auth: request rejected\" audit entry; warns = %v", log.warns)
}

// TestWrites_NonUUIDCaller_Returns401: GM-2/4/5 record an audit entry whose
// actor is the caller, so a non-UUID or nil x-user-id is refused before the
// transaction; otherwise the change would commit with no audit entry.
func TestWrites_NonUUIDCaller_Returns401(t *testing.T) {
	tenantID := uuid.New()
	bodies := map[string]any{
		"department-roles": httpadapter.DeptRoleMappingListRequest{Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "reviewers", RoleCode: "approver"}}},
		"tenant-roles":     httpadapter.TenantRoleMappingListRequest{Mappings: []httpadapter.TenantRoleMappingInput{}},
		"departments":      map[string]any{"mappings": []any{}},
	}
	for path, payload := range bodies {
		for _, caller := range []string{"iam-system", uuid.Nil.String()} {
			svc := &fakeService{err: errors.New("service must not be called")}
			handler := newTestRouter(t, svc)
			body, err := json.Marshal(payload)
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/"+path, bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-User-Id", caller)
			req.Header.Set("X-Tenant-Id", tenantID.String())
			req.Header.Set("X-Tenant-Roles", "tenant_owner")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("PUT %s as %q: expected 401, got %d: %s", path, caller, rec.Code, rec.Body.String())
			}
		}
	}
}
