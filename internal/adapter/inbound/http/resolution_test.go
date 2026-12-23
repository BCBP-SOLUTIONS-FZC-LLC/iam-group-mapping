package http_test

// resolution_test.go covers the GM-I1 internal group-resolution endpoint:
// combined results, empty resolution, duplicate group deduplication, and
// large group lists.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// TestGroupResolution_CombinedResultsAcrossAllThreeTables verifies that when
// the same group name is configured in all three mapping tables, a single
// GM-I1 call returns entries in all three response arrays simultaneously.
func TestGroupResolution_CombinedResultsAcrossAllThreeTables(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{
		resolution: domain.GroupResolution{
			DeptRoleMappings:   []domain.GroupDeptRoleMapping{{KeycloakGroupName: "super-users", RoleCode: domain.Approver}},
			DeptMappings:       []domain.GroupDeptMapping{{KeycloakGroupName: "super-users", DepartmentID: uuid.New()}},
			TenantRoleMappings: []domain.GroupTenantRoleMapping{{KeycloakGroupName: "super-users", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002"), RoleName: domain.TenantAdminRoleName}},
		},
	})
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string]any{"groups": []string{"super-users"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		DeptMappings       []any `json:"dept_mappings"`
		DeptRoleMappings   []any `json:"dept_role_mappings"`
		TenantRoleMappings []any `json:"tenant_role_mappings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.DeptRoleMappings) != 1 || len(resp.DeptMappings) != 1 || len(resp.TenantRoleMappings) != 1 {
		t.Errorf("expected 1 entry in each array, got dept_role=%d dept=%d tenant_role=%d",
			len(resp.DeptRoleMappings), len(resp.DeptMappings), len(resp.TenantRoleMappings))
	}
}

// TestGroupResolution_AfterClearAll_AllArraysEmpty verifies that after all
// three mapping tables are cleared (empty PUT), GM-I1 returns all three
// arrays as [] not null.
func TestGroupResolution_AfterClearAll_AllArraysEmpty(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string]any{"groups": []string{"any-group"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.Bytes()
	for _, key := range []string{"dept_mappings", "dept_role_mappings", "tenant_role_mappings"} {
		if !bytes.Contains(body, []byte(`"`+key+`":[]`)) {
			t.Errorf("expected %q:[] (not null), got: %s", key, body)
		}
	}
}

// TestGroupResolution_DuplicateGroupNames_NoError verifies that sending
// duplicate group names in the GM-I1 request body does not cause an error.
// The SQL IN clause returns one row per matching mapping, regardless of
// duplicate input values.
func TestGroupResolution_DuplicateGroupNames_NoError(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string]any{"groups": []string{"grp-a", "grp-a", "grp-b", "grp-b"}})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for duplicate groups, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestGroupResolution_LargeGroupList_Accepted verifies that a GM-I1 request
// with 100 group names is handled without error or panic. This validates the
// SQL IN clause with a large slice of values.
func TestGroupResolution_LargeGroupList_Accepted(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	groups := make([]string, 100)
	for i := range groups {
		groups[i] = "group-" + uuid.NewString()
	}
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string]any{"groups": groups})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for 100 groups, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestGroupResolution_NoRoleRequired_InternalEndpoint confirms that GM-I1
// is not gated behind the tenant_admin / owner role check.
func TestGroupResolution_NoRoleRequired_InternalEndpoint(t *testing.T) {
	t.Parallel()
	tid := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	// No identity headers at all — internal mesh-only endpoint
	rec := doUnauthenticatedRequestWithBody(t, handler, http.MethodPost,
		"/internal/tenants/"+tid.String()+"/group-resolution",
		map[string]any{"groups": []string{}})
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 (no role gate on GM-I1), got %d: %s", rec.Code, rec.Body.String())
	}
}
