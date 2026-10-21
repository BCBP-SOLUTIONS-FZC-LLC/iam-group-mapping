package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/problem"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// assertProblem decodes rec as an RFC 9457 problem and checks its status,
// media type and errorCode.
func assertProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) *problem.Problem {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status: got %d, want %d: %s", rec.Code, status, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !problem.IsProblemContentType(ct) {
		t.Fatalf("Content-Type: got %q, want application/problem+json", ct)
	}
	var p problem.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode problem %q: %v", rec.Body.String(), err)
	}
	if p.Status != status || p.ErrorCode != code {
		t.Fatalf("problem: got status %d errorCode %q, want %d %q: %s", p.Status, p.ErrorCode, status, code, rec.Body.String())
	}
	return &p
}

// TestProblem_BusinessCodes asserts every domain.ErrCode* renders as its
// registered problem type: fixed status, application/problem+json, the
// domain code uppercased as errorCode, the domain message as detail, and a
// type URI in the iam-group-mapping domain.
func TestProblem_BusinessCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err    *domain.Error
		status int
		code   string
	}{
		{domain.ErrInvalidRequest, http.StatusBadRequest, "INVALID_REQUEST"},
		{domain.ErrInvalidRole, http.StatusBadRequest, "INVALID_ROLE"},
		{domain.ErrRoleAssignmentForbidden, http.StatusForbidden, "ROLE_ASSIGNMENT_FORBIDDEN"},
		{domain.NewError(domain.ErrCodeConflict, "conflicting concurrent write"), http.StatusConflict, "MAPPING_CONFLICT"},
		{domain.ErrDepartmentNotInCatalog, http.StatusUnprocessableEntity, "DEPARTMENT_NOT_IN_CATALOG"},
		{domain.ErrCatalogUnavailable, http.StatusServiceUnavailable, "CATALOG_SERVICE_UNAVAILABLE"},
		{domain.ErrDBUnavailable, http.StatusServiceUnavailable, "DB_UNAVAILABLE"},
		{domain.NewError(domain.ErrCodeTimeout, "request timed out"), http.StatusServiceUnavailable, "REQUEST_TIMEOUT"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			handler := newTestRouter(t, &fakeService{err: tc.err})
			tid := uuid.New()
			rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "tenant_admin")
			p := assertProblem(t, rec, tc.status, tc.code)
			if p.Detail != tc.err.Message {
				t.Errorf("detail: got %q, want the domain message %q", p.Detail, tc.err.Message)
			}
			if !strings.Contains(p.Type, "/iam-group-mapping/") {
				t.Errorf("type: got %q, want an iam-group-mapping type URI", p.Type)
			}
		})
	}
}

// forbiddenDetail is the one 403 detail for both a role failure and a
// cross-tenant path, so a caller cannot tell which check failed (GM-D9).
const forbiddenDetail = "The caller may not perform this operation on this tenant."

// TestProblem_CrossCuttingCodes asserts the non-business error paths use the
// platform problem types (and the service's 499 type).
func TestProblem_CrossCuttingCodes(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	for _, tc := range []struct {
		name   string
		svcErr error
		do     func(t *testing.T, h http.Handler) *httptest.ResponseRecorder
		status int
		code   string
	}{
		{"no route", nil, func(_ *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doUnauthenticatedRequest(h, http.MethodGet, "/no/such/route")
		}, http.StatusNotFound, "NOT_FOUND"},
		{"wrong method", nil, func(_ *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doUnauthenticatedRequest(h, http.MethodDelete, "/healthz")
		}, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED"},
		{"no role", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doRequest(t, h, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "")
		}, http.StatusForbidden, "FORBIDDEN"},
		{"other tenant", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doRequest(t, h, http.MethodGet, pathForTenant(uuid.New(), "tenant-roles"), nil, tid, "tenant_admin")
		}, http.StatusForbidden, "FORBIDDEN"},
		{"wrong content type", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return putRaw(t, h, pathForTenant(tid, "tenant-roles"), "text/plain", []byte(`{"mappings":[]}`), tid, "tenant_admin")
		}, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE"},
		{"malformed body", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return putRaw(t, h, pathForTenant(tid, "tenant-roles"), "application/json", []byte(`{not json`), tid, "tenant_admin")
		}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"missing field", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return putRaw(t, h, pathForTenant(tid, "tenant-roles"), "application/json", []byte(`{}`), tid, "tenant_admin")
		}, http.StatusBadRequest, "VALIDATION_FAILED"},
		{"oversized body", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			body := `{"mappings":[{"keycloak_group_name":"` + strings.Repeat("x", 2<<20) + `","role_code":"tenant_admin"}]}`
			return putRaw(t, h, pathForTenant(tid, "tenant-roles"), "application/json", []byte(body), tid, "tenant_admin")
		}, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE"},
		{"malformed tenant id", nil, func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doUnauthenticatedRequestWithBody(t, h, http.MethodPost, "/internal/tenants/not-a-uuid/group-resolution", map[string]any{"groups": []string{"g"}})
		}, http.StatusBadRequest, "INVALID_REQUEST"},
		{"client canceled", fmt.Errorf("query: %w", context.Canceled), func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doRequest(t, h, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "tenant_admin")
		}, 499, "CLIENT_CLOSED_REQUEST"},
		{"unclassified error", errors.New("boom: secret detail"), func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doRequest(t, h, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "tenant_admin")
		}, http.StatusInternalServerError, "INTERNAL_ERROR"},
		{"unmapped domain code", domain.NewError(domain.ErrCodeInternal, "secret detail"), func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return doRequest(t, h, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "tenant_admin")
		}, http.StatusInternalServerError, "INTERNAL_ERROR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := newTestRouter(t, &fakeService{err: tc.svcErr})
			p := assertProblem(t, tc.do(t, handler), tc.status, tc.code)
			if tc.code == "FORBIDDEN" && p.Detail != forbiddenDetail {
				t.Errorf("both 403 checks must share one detail (GM-D9); got %q", p.Detail)
			}
			if tc.status >= 500 && strings.Contains(p.Detail, "secret") {
				t.Errorf("a 5xx must not leak the cause: detail %q", p.Detail)
			}
		})
	}
}
