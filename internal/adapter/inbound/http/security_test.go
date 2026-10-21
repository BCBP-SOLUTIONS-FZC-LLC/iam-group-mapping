package http_test

// security_test.go covers the security properties of every HTTP endpoint:
// authentication (missing identity headers), authorization (wrong roles),
// injection resistance, verb-override protection, and CORS isolation.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// authErrorBody is the standard error envelope shape.
type authErrorBody struct {
	Detail    string `json:"detail"`
	ErrorCode string `json:"errorCode"`
}

func decodeAuthError(t *testing.T, rec *httptest.ResponseRecorder) authErrorBody {
	t.Helper()
	var e authErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode error body: %v — raw: %s", err, rec.Body.String())
	}
	return e
}

// ── Authentication ────────────────────────────────────────────────────────────

// TestAuthentication_MissingHeaders_Returns401 verifies that the gincommon
// ProtectedMiddlewares gate rejects requests with no identity headers.
func TestAuthentication_MissingHeaders_Returns401(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	paths := []string{
		"/api/v1/tenants/" + tid.String() + "/group-mappings/department-roles",
		"/api/v1/tenants/" + tid.String() + "/group-mappings/departments",
		"/api/v1/tenants/" + tid.String() + "/group-mappings/tenant-roles",
	}
	for _, p := range paths {
		p := p
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			rec := doUnauthenticatedRequest(handler, http.MethodGet, p)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("expected 401, got %d", rec.Code)
			}
		})
	}
}

// TestAuthentication_ErrorCode_MatchesGincommon verifies the actual error
// code from gincommon ProtectedMiddlewares ("missing or invalid authentication
// headers") is returned — not "internal_server_error" as the spec formerly
// documented incorrectly.
func TestAuthentication_ErrorCode_MatchesGincommon(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	rec := doUnauthenticatedRequest(handler, http.MethodGet,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
	e := decodeAuthError(t, rec)
	const wantCode = "Missing or invalid authentication headers."
	if e.Detail != wantCode {
		t.Errorf("expected error=%q (gincommon), got %q", wantCode, e.Detail)
	}
}

// TestAuthentication_ForgedRoles_NoUserID_Returns401 verifies that
// presenting X-Tenant-Roles without X-User-Id is rejected. The gateway is
// expected to strip and re-set all identity headers; without X-User-Id the
// identity is incomplete and gincommon refuses the request.
func TestAuthentication_ForgedRoles_NoUserID_Returns401(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-Tenant-Id", tid.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 when X-User-Id is absent, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestAuthentication_ForgedRoles_NoTenantID_Returns401 mirrors the above for
// missing X-Tenant-Id.
func TestAuthentication_ForgedRoles_NoTenantID_Returns401(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 when X-Tenant-Id is absent, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── Authorization ─────────────────────────────────────────────────────────────

// TestAuthorization_ForbiddenErrorCode verifies that the requireRoles
// middleware returns errorCode FORBIDDEN (not INTERNAL_ERROR) on 403.
func TestAuthorization_ForbiddenErrorCode(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	rec := doRequest(t, handler, http.MethodGet,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles",
		nil, tid, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
	e := decodeAuthError(t, rec)
	if e.ErrorCode != "FORBIDDEN" {
		t.Errorf("expected errorCode=FORBIDDEN, got %q", e.ErrorCode)
	}
}

// TestAuthorization_PlainMember_Forbidden checks that a plain member role
// cannot read any group mapping endpoint.
func TestAuthorization_PlainMember_Forbidden(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{
		deptRoleMappings: []domain.GroupDeptRoleMapping{},
	})
	tid := uuid.New()
	paths := []string{
		"/api/v1/tenants/" + tid.String() + "/group-mappings/department-roles",
		"/api/v1/tenants/" + tid.String() + "/group-mappings/departments",
		"/api/v1/tenants/" + tid.String() + "/group-mappings/tenant-roles",
	}
	for _, p := range paths {
		p := p
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			rec := doRequest(t, handler, http.MethodGet, p, nil, tid, "member")
			if rec.Code != http.StatusForbidden {
				t.Errorf("member role on %s: expected 403, got %d", p, rec.Code)
			}
		})
	}
}

// TestAuthorization_TenderAdmin_Forbidden verifies tender_admin cannot access
// group mapping configuration endpoints.
func TestAuthorization_TenderAdmin_Forbidden(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	rec := doRequest(t, handler, http.MethodGet,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles",
		nil, tid, "tender_admin")
	if rec.Code != http.StatusForbidden {
		t.Errorf("expected 403 for tender_admin, got %d", rec.Code)
	}
}

// ── Injection resistance ──────────────────────────────────────────────────────

// TestSQLInjection_InGroupName_DoesNotCause500 verifies that a SQL injection
// payload in keycloak_group_name is rejected cleanly (400 domain error) or
// accepted as a literal string — never causes a 500 that would indicate the
// injection succeeded or panicked the service.
func TestSQLInjection_InGroupName_DoesNotCause500(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	payload := "'; DROP TABLE group_dept_role_mappings; --"
	body, _ := jsonBytes(map[string]any{
		"mappings": []map[string]any{{"keycloak_group_name": payload, "role_code": "reviewer"}},
	})
	rec := putJSON(t, handler,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles",
		body, tid, "tenant_admin")
	if rec.Code == http.StatusInternalServerError {
		t.Errorf("SQL injection payload caused 500 — must return 200 (stored safely) or 400 (rejected): got %d: %s",
			rec.Code, rec.Body.String())
	}
}

// ── Verb-tunneling protection ────────────────────────────────────────────────

// TestVerbOverrideHeader_IsIgnored verifies that X-HTTP-Method-Override is
// not honored. Gin does not implement verb tunneling by default.
func TestVerbOverrideHeader_IsIgnored(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	req := httptest.NewRequest(http.MethodGet,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tid.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	req.Header.Set("X-HTTP-Method-Override", "DELETE")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected GET behavior (200) ignoring X-HTTP-Method-Override:DELETE, got %d", rec.Code)
	}
}

// ── CORS isolation ────────────────────────────────────────────────────────────

// TestCORS_OptionsRequest_NoAccessControlHeaders verifies that this internal
// service does not expose CORS Access-Control-Allow-Origin headers. OPTIONS
// requests on any registered path return 405 (method not allowed) without
// CORS headers.
func TestCORS_OptionsRequest_NoAccessControlHeaders(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	req := httptest.NewRequest(http.MethodOptions,
		"/api/v1/tenants/"+tid.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("Origin", "https://evil.example.com")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Errorf("expected non-200 for OPTIONS on internal service, got 200")
	}
	if v := rec.Header().Get("Access-Control-Allow-Origin"); v != "" {
		t.Errorf("expected no CORS header, got Access-Control-Allow-Origin: %q", v)
	}
}

// ── Helpers local to security_test.go ────────────────────────────────────────

func jsonBytes(v any) ([]byte, error) {
	return json.Marshal(v)
}

func putJSON(t *testing.T, handler http.Handler, path string, body []byte, tid uuid.UUID, roles string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tid.String())
	if roles != "" {
		req.Header.Set("X-Tenant-Roles", roles)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// putRaw sends a PUT with arbitrary Content-Type.
func putRaw(t *testing.T, handler http.Handler, path, ct string, body []byte, tid uuid.UUID, roles string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, path, bytes.NewReader(body))
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tid.String())
	if roles != "" {
		req.Header.Set("X-Tenant-Roles", roles)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// mustJSON marshals v or fatals the test.
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

// pathForTenant returns the full URL path for a given tenant and route suffix.
func pathForTenant(tid uuid.UUID, suffix string) string {
	return "/api/v1/tenants/" + tid.String() + "/group-mappings/" + suffix
}

// TestBodySizeLimit_OversizedPayload_Rejected verifies that the
// maxBodySizeMiddleware (1 MiB cap) prevents memory exhaustion from large
// JSON bodies. A 2 MiB body must be rejected — not cause a 200 or 500.
func TestBodySizeLimit_OversizedPayload_Rejected(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	junk := strings.Repeat("x", 2<<20) // 2 MiB
	body := []byte(`{"mappings":[{"keycloak_group_name":"` + junk + `","role_code":"reviewer"}]}`)
	rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", body, tid, "tenant_admin")
	if rec.Code == http.StatusOK || rec.Code >= 500 {
		t.Errorf("expected 400/413 for 2 MiB body, got %d", rec.Code)
	}
}
