package http_test

// request_hardening_test.go covers the full-replacement safety rails on
// every PUT body and the GM-I1 request: a required "mappings" envelope, a
// per-request entry cap, case-insensitive duplicate detection, and
// whitespace-trimmed group names.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

var putSuffixes = []string{"department-roles", "departments", "tenant-roles"}

func entryFor(suffix, group string) map[string]any {
	switch suffix {
	case "departments":
		return map[string]any{"keycloak_group_name": group, "department_id": uuid.New().String()}
	case "tenant-roles":
		return map[string]any{"keycloak_group_name": group, "role_id": "00000001-0000-0000-0000-000000000003"}
	default:
		return map[string]any{"keycloak_group_name": group, "role_code": "reviewer"}
	}
}

// TestPUT_MissingOrMisspelledMappingsKey_Rejected guards against a PUT whose
// envelope key is absent or misspelled silently decoding to an empty desired
// state — which, for a full replacement, would delete every mapping.
func TestPUT_MissingOrMisspelledMappingsKey_Rejected(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	for _, suffix := range putSuffixes {
		for name, body := range map[string]string{
			"empty object": `{}`,
			"misspelled":   `{"mapping":[]}`,
			"null":         `{"mappings":null}`,
		} {
			t.Run(suffix+"/"+name, func(t *testing.T) {
				rec := putRaw(t, handler, pathForTenant(tid, suffix), "application/json", []byte(body), tid, "tenant_admin")
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
				}
			})
		}
	}
}

// TestPUT_ExplicitEmptyMappings_Accepted verifies that clearing a table is
// still possible — it just has to be said explicitly.
func TestPUT_ExplicitEmptyMappings_Accepted(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	for _, suffix := range putSuffixes {
		rec := putRaw(t, handler, pathForTenant(tid, suffix), "application/json", []byte(`{"mappings":[]}`), tid, "tenant_admin")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200 for explicit [], got %d: %s", suffix, rec.Code, rec.Body.String())
		}
	}
}

// TestPUT_TooManyEntries_Rejected verifies the 500-entry cap.
func TestPUT_TooManyEntries_Rejected(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	for _, suffix := range putSuffixes {
		for _, n := range []int{500, 501} {
			entries := make([]map[string]any, n)
			for i := range entries {
				entries[i] = entryFor(suffix, fmt.Sprintf("group-%d", i))
			}
			rec := putRaw(t, handler, pathForTenant(tid, suffix), "application/json", mustJSON(t, map[string]any{"mappings": entries}), tid, "tenant_admin")
			want := http.StatusOK
			if n > 500 {
				want = http.StatusBadRequest
			}
			if rec.Code != want {
				t.Fatalf("%s with %d entries: expected %d, got %d", suffix, n, want, rec.Code)
			}
		}
	}
}

// TestPUT_CaseVariantDuplicates_Rejected verifies that "Admins" and
// "admins" count as the same group, matching GM-I1 resolution and the DB's
// case-insensitive unique index.
func TestPUT_CaseVariantDuplicates_Rejected(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	deptID := uuid.New().String()
	bodies := map[string]any{
		"department-roles": []map[string]any{
			{"keycloak_group_name": "Admins", "role_code": "reviewer"},
			{"keycloak_group_name": "admins", "role_code": "approver"},
		},
		"tenant-roles": []map[string]any{
			{"keycloak_group_name": "Admins", "role_id": "00000001-0000-0000-0000-000000000003"},
			{"keycloak_group_name": "ADMINS", "role_id": "00000001-0000-0000-0000-000000000002"},
		},
		"departments": []map[string]any{
			{"keycloak_group_name": "Admins", "department_id": deptID},
			{"keycloak_group_name": "admins", "department_id": deptID},
		},
	}
	for suffix, entries := range bodies {
		rec := putRaw(t, handler, pathForTenant(tid, suffix), "application/json", mustJSON(t, map[string]any{"mappings": entries}), tid, "tenant_admin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400 for case-variant duplicates, got %d: %s", suffix, rec.Code, rec.Body.String())
		}
	}
}

// TestPUT_GroupNamesTrimmed verifies surrounding whitespace is stripped
// before storage, so a stored name always matches a GM-I1 lookup.
func TestPUT_GroupNamesTrimmed(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	for _, suffix := range putSuffixes {
		rec := putRaw(t, handler, pathForTenant(tid, suffix), "application/json",
			mustJSON(t, map[string]any{"mappings": []map[string]any{entryFor(suffix, "  Admins \t")}}), tid, "tenant_admin")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", suffix, rec.Code, rec.Body.String())
		}
		var resp struct {
			Mappings []struct {
				KeycloakGroupName string `json:"keycloak_group_name"`
			} `json:"mappings"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(resp.Mappings) != 1 || resp.Mappings[0].KeycloakGroupName != "Admins" {
			t.Fatalf("%s: expected trimmed name %q, got %+v", suffix, "Admins", resp.Mappings)
		}
	}
}

// TestGroupResolution_MissingOrOversizedGroups_Rejected verifies GM-I1's
// request bounds.
func TestGroupResolution_MissingOrOversizedGroups_Rejected(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	path := "/internal/tenants/" + uuid.New().String() + "/group-resolution"

	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost, path, map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a missing groups key, got %d", rec.Code)
	}

	groups := strings.Split(strings.Repeat("g,", 1001), ",")[:1001]
	rec = doUnauthenticatedRequestWithBody(t, handler, http.MethodPost, path, map[string]any{"groups": groups})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 1001 groups, got %d", rec.Code)
	}
}

// TestPUT_RoleAssignmentForbidden_Is403 verifies the ownership rule's error
// reaches the caller as 403 ROLE_ASSIGNMENT_FORBIDDEN.
func TestPUT_RoleAssignmentForbidden_Is403(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{err: domain.ErrRoleAssignmentForbidden})
	tid := uuid.New()
	rec := putRaw(t, handler, pathForTenant(tid, "tenant-roles"), "application/json",
		mustJSON(t, map[string]any{"mappings": []map[string]any{{"keycloak_group_name": "g", "role_id": "00000001-0000-0000-0000-000000000001"}}}), tid, "tenant_admin")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"errorCode":"ROLE_ASSIGNMENT_FORBIDDEN"`) {
		t.Fatalf("expected 403 ROLE_ASSIGNMENT_FORBIDDEN, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestUnknownRouteAndMethod_UseErrorEnvelope verifies 404/405 answer with
// the standard JSON envelope (not Gin's plain text) and carry the API
// security headers.
func TestUnknownRouteAndMethod_UseErrorEnvelope(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	for _, tc := range []struct {
		method, path, code string
		status             int
	}{
		{http.MethodGet, "/no/such/route", "NOT_FOUND", http.StatusNotFound},
		{http.MethodDelete, "/healthz", "METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed},
	} {
		rec := doUnauthenticatedRequest(handler, tc.method, tc.path)
		var body struct {
			ErrorCode string `json:"errorCode"`
			Status    int    `json:"status"`
		}
		if rec.Code != tc.status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.ErrorCode != tc.code {
			t.Fatalf("%s %s: expected %d %q envelope, got %d: %s", tc.method, tc.path, tc.status, tc.code, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s %s: expected nosniff header", tc.method, tc.path)
		}
	}
}

// TestTimeouts_Are503RequestTimeout verifies a timed-out request (DB
// statement_timeout classified by the repository, or the request deadline
// expiring elsewhere) is a 503, not an unexplained 500.
func TestTimeouts_Are503RequestTimeout(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	for name, err := range map[string]error{
		"classified":        domain.NewError(domain.ErrCodeTimeout, "request timed out"),
		"deadline exceeded": fmt.Errorf("catalog: %w", context.DeadlineExceeded),
	} {
		handler := newTestRouter(t, &fakeService{err: err})
		rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", []byte(`{"mappings":[]}`), tid, "tenant_admin")
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"errorCode":"REQUEST_TIMEOUT"`) {
			t.Fatalf("%s: expected 503 REQUEST_TIMEOUT, got %d: %s", name, rec.Code, rec.Body.String())
		}
	}
}
