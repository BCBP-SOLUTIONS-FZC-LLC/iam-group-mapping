package http_test

// contract_response_test.go verifies the API response contract:
// JSON envelope shapes, error body fields, Content-Type headers, and the
// exact key names and array-not-null guarantees documented in the OpenAPI
// and LLD specs.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
)

// ── Response envelope shape ───────────────────────────────────────────────────

// TestResponseEnvelope_DeptRoles_IsWrappedObject asserts that GET
// /department-roles returns {"mappings":[…]} not a bare array.
func TestResponseEnvelope_DeptRoles_IsWrappedObject(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "department-roles"), nil, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte(`{"mappings":`)) {
		t.Errorf("expected {\"mappings\":... envelope, got: %s", rec.Body.String())
	}
}

// TestResponseEnvelope_Departments_IsWrappedObject asserts the same for GET
// /departments.
func TestResponseEnvelope_Departments_IsWrappedObject(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "departments"), nil, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte(`{"mappings":`)) {
		t.Errorf("expected {\"mappings\":... envelope, got: %s", rec.Body.String())
	}
}

// TestResponseEnvelope_TenantRoles_IsWrappedObject asserts the same for GET
// /tenant-roles (the new GM-6 endpoint, §5).
func TestResponseEnvelope_TenantRoles_IsWrappedObject(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte(`{"mappings":`)) {
		t.Errorf("expected {\"mappings\":... envelope, got: %s", rec.Body.String())
	}
}

// ── Never-null guarantees ─────────────────────────────────────────────────────

// TestNeverNull_DeptMappings verifies that an empty tenant returns
// "mappings":[] (not null) from GET /departments.
func TestNeverNull_DeptMappings(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{deptMappings: []domain.GroupDeptMapping{}})
	rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "departments"), nil, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"mappings":[]`)) {
		t.Errorf("expected mappings:[] (not null), got: %s", rec.Body.String())
	}
}

// TestNeverNull_TenantRoleMappings verifies the same for GET /tenant-roles
// (GM-6).
func TestNeverNull_TenantRoleMappings(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{tenantRoleMappings: []domain.GroupTenantRoleMapping{}})
	rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "tenant-roles"), nil, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"mappings":[]`)) {
		t.Errorf("expected mappings:[] (not null), got: %s", rec.Body.String())
	}
}

// TestNeverNull_GroupResolution verifies that GM-I1 returns all three arrays
// as [] not null when no groups match.
func TestNeverNull_GroupResolution(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string][]string{"groups": {}})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.Bytes()
	for _, key := range []string{"dept_mappings", "dept_role_mappings", "tenant_role_mappings"} {
		if !bytes.Contains(body, []byte(`"`+key+`":[]`)) {
			t.Errorf("expected %q:[] (not null) in GM-I1 response, got: %s", key, body)
		}
	}
}

// ── GM-I1 key names ───────────────────────────────────────────────────────────

// TestGroupResolution_KeyNames_MatchSpec verifies that the GM-I1 response
// has exactly the three keys specified in the OpenAPI contract, with no
// transposed or extra keys.
func TestGroupResolution_KeyNames_MatchSpec(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string][]string{"groups": {}})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal GM-I1 body: %v — raw: %s", err, rec.Body.String())
	}
	for _, k := range []string{"dept_mappings", "dept_role_mappings", "tenant_role_mappings"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("missing key %q in GM-I1 response: %v", k, raw)
		}
	}
	if len(raw) != 3 {
		t.Errorf("expected exactly 3 keys, got %d: %v", len(raw), raw)
	}
}

// ── Error envelope fields ─────────────────────────────────────────────────────

// TestErrorEnvelope_AllFourFieldsPresent verifies that every non-2xx response
// includes all four required fields from gincommon.ErrorResponse: error,
// status, trace_id, request_id.
func TestErrorEnvelope_AllFourFieldsPresent(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/not-a-uuid/group-mappings/department-roles", nil, tid, "tenant_admin")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal error body: %v", err)
	}
	for _, field := range []string{"error", "status", "trace_id", "request_id"} {
		if _, ok := raw[field]; !ok {
			t.Errorf("required field %q missing from error response: %s", field, rec.Body.String())
		}
	}
}

// ── Content-Type headers ──────────────────────────────────────────────────────

// TestResponseContentType_JSON_OnSuccess verifies that all 200 responses
// carry Content-Type: application/json.
func TestResponseContentType_JSON_OnSuccess(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	rec := doRequest(t, handler, http.MethodGet, pathForTenant(tid, "department-roles"), nil, tid, "tenant_admin")
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("expected Content-Type: application/json on 200, got %q", ct)
	}
}

// TestResponseContentType_JSON_OnError verifies that 4xx error responses
// also carry Content-Type: application/json.
func TestResponseContentType_JSON_OnError(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	rec := doRequest(t, handler, http.MethodGet, "/api/v1/tenants/not-a-uuid/group-mappings/department-roles", nil, tid, "tenant_admin")
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("expected Content-Type: application/json on error response, got %q", ct)
	}
}

// TestRequestContentType_CharsetSuffix_Accepted verifies that
// Content-Type: application/json;charset=UTF-8 (with charset parameter) is
// accepted for PUT requests.
func TestRequestContentType_CharsetSuffix_Accepted(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{})
	body := mustJSON(t, map[string]any{"mappings": []any{}})
	rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json;charset=UTF-8", body, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 with charset suffix, got %d: %s", rec.Code, rec.Body.String())
	}
}
