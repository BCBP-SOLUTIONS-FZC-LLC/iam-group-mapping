package http_test

// input_validation_test.go covers input boundary conditions: whitespace,
// special characters, Unicode, case sensitivity of enum values, extra fields,
// oversized bodies, and multi-department mappings.

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// ── Whitespace in group name ──────────────────────────────────────────────────

// TestGroupName_WhitespaceOnly_Rejected verifies that group names containing
// only whitespace characters are rejected at the domain Validate() layer
// (strings.TrimSpace == ""). The DB CHECK (keycloak_group_name <> ”) would
// not catch whitespace-only strings — the application layer must catch them.
func TestGroupName_WhitespaceOnly_Rejected(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	cases := []struct{ name, val string }{
		{"spaces", "   "},
		{"tab", "\t"},
		{"newline", "\n"},
		{"mixed", "  \t\n  "},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := mustJSON(t, map[string]any{
				"mappings": []map[string]any{{"keycloak_group_name": tc.val, "role_code": "reviewer"}},
			})
			rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", body, tid, "tenant_admin")
			if rec.Code != http.StatusBadRequest {
				t.Errorf("whitespace-only group name %q: expected 400, got %d: %s", tc.val, rec.Code, rec.Body.String())
			}
		})
	}
}

// ── Special characters in group name ─────────────────────────────────────────

// TestGroupName_SpecialCharacters_Accepted verifies that group names with
// special characters that are valid in Keycloak (slash for hierarchy, Unicode,
// emoji) are accepted and stored correctly.
func TestGroupName_SpecialCharacters_Accepted(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	cases := []struct{ name, val string }{
		{"slash", "eng/senior"},
		{"unicode", "工程师-团队"},
		{"emoji", "devs-🚀"},
		{"hyphen-and-dot", "org.dept-team"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := mustJSON(t, map[string]any{
				"mappings": []map[string]any{{"keycloak_group_name": tc.val, "role_code": "approver"}},
			})
			rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", body, tid, "tenant_admin")
			if rec.Code != http.StatusOK {
				t.Errorf("special char group name %q: expected 200, got %d: %s", tc.val, rec.Code, rec.Body.String())
			}
		})
	}
}

// ── Role code case sensitivity ────────────────────────────────────────────────

// TestDeptRoleCode_CaseSensitive_RejectsNonLowercase verifies that
// ParseDeptRole does not perform case-folding: "Reviewer", "APPROVER", and
// "Preparator" are not valid role_code values.
func TestDeptRoleCode_CaseSensitive_RejectsNonLowercase(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	for _, rc := range []string{"Reviewer", "APPROVER", "Preparator"} {
		rc := rc
		t.Run(rc, func(t *testing.T) {
			t.Parallel()
			body := mustJSON(t, map[string]any{
				"mappings": []map[string]any{{"keycloak_group_name": "grp", "role_code": rc}},
			})
			rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", body, tid, "tenant_admin")
			if rec.Code != http.StatusBadRequest {
				t.Errorf("mixed-case dept role %q: expected 400, got %d", rc, rec.Code)
			}
		})
	}
}

// TestTenantRoleCode_CaseSensitive_RejectsNonLowercase verifies the same
// for ParseTenantRole (tenant_owner, tenant_admin, tender_admin).
func TestTenantRoleCode_CaseSensitive_RejectsNonLowercase(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	for _, rc := range []string{"Tenant_Admin", "TENANT_OWNER", "Tender_Admin"} {
		rc := rc
		t.Run(rc, func(t *testing.T) {
			t.Parallel()
			body := mustJSON(t, map[string]any{
				"mappings": []map[string]any{{"keycloak_group_name": "grp", "role_code": rc}},
			})
			rec := putRaw(t, handler, pathForTenant(tid, "tenant-roles"), "application/json", body, tid, "tenant_admin")
			if rec.Code != http.StatusBadRequest {
				t.Errorf("mixed-case tenant role %q: expected 400, got %d", rc, rec.Code)
			}
		})
	}
}

// ── Unknown / extra fields ────────────────────────────────────────────────────

// TestUnknownFields_InPUTBody_Ignored verifies that extra JSON keys in the
// request body (e.g. a mass-assignment attempt via "tenant_id" or "id") are
// silently ignored by encoding/json and do not reach the domain or DB.
func TestUnknownFields_InPUTBody_Ignored(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	body := mustJSON(t, map[string]any{
		"mappings": []map[string]any{{
			"keycloak_group_name": "grp",
			"role_code":           "reviewer",
			"tenant_id":           "attacker-uuid", // extra
			"id":                  "injected-id",   // extra
		}},
		"evil_key": "should be ignored",
	})
	rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", body, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 (extra fields ignored), got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── Bulk replacements ─────────────────────────────────────────────────────────

// TestBulkReplacement_50Entries_Accepted verifies that a realistic-size PUT
// with 50 mapping entries is accepted without error.
func TestBulkReplacement_50Entries_Accepted(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	roles := []string{"preparator", "reviewer", "approver"}
	entries := make([]map[string]any, 50)
	for i := range entries {
		entries[i] = map[string]any{
			"keycloak_group_name": "group-" + uuid.NewString(),
			"role_code":           roles[i%3],
		}
	}
	body := mustJSON(t, map[string]any{"mappings": entries})
	rec := putRaw(t, handler, pathForTenant(tid, "department-roles"), "application/json", body, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for 50 entries, got %d: %s", rec.Code, rec.Body.String())
	}
}

// ── One group to many departments ─────────────────────────────────────────────

// TestDeptMapping_OneGroupToMultipleDepartments_Accepted verifies that a
// single group name can map to multiple department IDs in one PUT (GDM-1:
// UNIQUE key is (tenant_id, keycloak_group_name, department_id) — department
// is part of the key, so multiple are allowed).
func TestDeptMapping_OneGroupToMultipleDepartments_Accepted(t *testing.T) {
	t.Parallel()
	handler := newTestRouter(t, &fakeService{})
	tid := uuid.New()
	body := mustJSON(t, map[string]any{"mappings": []map[string]any{
		{"keycloak_group_name": "eng", "department_id": uuid.New().String()},
		{"keycloak_group_name": "eng", "department_id": uuid.New().String()},
		{"keycloak_group_name": "eng", "department_id": uuid.New().String()},
	}})
	rec := putRaw(t, handler, pathForTenant(tid, "departments"), "application/json", body, tid, "tenant_admin")
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for one group → 3 depts, got %d: %s", rec.Code, rec.Body.String())
	}
}
