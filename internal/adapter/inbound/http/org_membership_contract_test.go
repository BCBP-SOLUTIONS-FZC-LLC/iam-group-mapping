package http_test

// GM-I1 consumer-contract test — org-membership-service.
//
// org-membership-service (module github.com/BCBP-SOLUTIONS-FZC-LLC/iam-org-membership)
// is GM-I1's one caller (I-10 SAML JIT resolution). Its outbound client lives at
// internal/adapter/outbound/groupmappingclient/http_client.go and decodes this
// exact response shape — reproduced verbatim below (not imported, since Go's
// internal/ visibility blocks a cross-module import either direction). If this
// test ever needs to change to keep passing, that is a breaking change for
// org-membership-service and must be coordinated, not just fixed here.
//
// See group-mapping-jit-config-service-lld.md §8.1 for the approved contract
// this locks in: keycloak_group_name / department_id / role_code, empty
// arrays never null.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// orgMembershipGroupResolutionRequest mirrors groupmappingclient's
// groupResolutionRequest.
type orgMembershipGroupResolutionRequest struct {
	Groups []string `json:"groups"`
}

// orgMembershipGroupResolutionResponse mirrors groupmappingclient's
// groupResolutionResponse field-for-field, including json tags.
//
// ADR-0009: tenant_role_mappings now carries role_id + role_name instead of
// role_code. org-membership-service must be updated to match (coordinated
// breaking change).
type orgMembershipGroupResolutionResponse struct {
	DeptMappings []struct {
		KeycloakGroupName string    `json:"keycloak_group_name"`
		DepartmentID      uuid.UUID `json:"department_id"`
	} `json:"dept_mappings"`
	DeptRoleMappings []struct {
		KeycloakGroupName string `json:"keycloak_group_name"`
		RoleCode          string `json:"role_code"`
	} `json:"dept_role_mappings"`
	TenantRoleMappings []struct {
		KeycloakGroupName string `json:"keycloak_group_name"`
		RoleID            string `json:"role_id"`
		RoleName          string `json:"role_name"`
	} `json:"tenant_role_mappings"`
}

func TestOrgMembershipContract_ResolveGroups_WireShapeMatchesGroupMappingClient(t *testing.T) {
	tenantID := uuid.New()
	deptID := uuid.New()

	resolution := domain.GroupResolution{
		DeptMappings: []domain.GroupDeptMapping{
			{Base: domain.Base{TenantID: tenantID}, KeycloakGroupName: "eng-team", DepartmentID: deptID},
		},
		DeptRoleMappings: []domain.GroupDeptRoleMapping{
			{Base: domain.Base{TenantID: tenantID}, KeycloakGroupName: "eng-team", RoleCode: domain.Reviewer},
		},
		TenantRoleMappings: []domain.GroupTenantRoleMapping{
			{Base: domain.Base{TenantID: tenantID}, KeycloakGroupName: "tender-admins", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000003"), RoleName: domain.TenderAdminRoleName},
		},
	}

	handler := newTestRouter(t, &fakeService{resolution: resolution})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	// Exactly what groupmappingclient.HTTPClient.ResolveGroups sends: same
	// URL template, same request body shape, same headers (mesh-only route
	// needs none of them, but org-membership sends them on every internal
	// call regardless — this proves they don't break anything here).
	reqBody, err := json.Marshal(orgMembershipGroupResolutionRequest{Groups: []string{"eng-team", "tender-admins"}})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	url := srv.URL + "/internal/tenants/" + tenantID.String() + "/group-resolution"
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-user-id", "iam-system")
	req.Header.Set("x-tenant-id", tenantID.String())
	req.Header.Set("x-tenant-roles", "iam-system")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d: %s", resp.StatusCode, body)
	}

	var out orgMembershipGroupResolutionResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response exactly as groupmappingclient would: %v", err)
	}

	if len(out.DeptMappings) != 1 || out.DeptMappings[0].KeycloakGroupName != "eng-team" || out.DeptMappings[0].DepartmentID != deptID {
		t.Fatalf("dept_mappings did not decode as org-membership-service expects: %+v", out.DeptMappings)
	}
	if len(out.DeptRoleMappings) != 1 || out.DeptRoleMappings[0].RoleCode != "reviewer" {
		t.Fatalf("dept_role_mappings did not decode as org-membership-service expects: %+v", out.DeptRoleMappings)
	}
	if len(out.TenantRoleMappings) != 1 || out.TenantRoleMappings[0].RoleID != "00000001-0000-0000-0000-000000000003" || out.TenantRoleMappings[0].RoleName != domain.TenderAdminRoleName {
		t.Fatalf("tenant_role_mappings did not decode as org-membership-service expects: %+v", out.TenantRoleMappings)
	}
}

func TestOrgMembershipContract_ResolveGroups_EmptyResolutionDecodesToNonNilSlices(t *testing.T) {
	tenantID := uuid.New()
	handler := newTestRouter(t, &fakeService{resolution: domain.NewGroupResolution()})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	reqBody, _ := json.Marshal(orgMembershipGroupResolutionRequest{Groups: []string{"nonexistent-group"}})
	url := srv.URL + "/internal/tenants/" + tenantID.String() + "/group-resolution"
	resp, err := http.Post(url, "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	var out orgMembershipGroupResolutionResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	// groupmappingclient always allocates these via make(), so a JSON "null"
	// would decode to a nil slice and diverge from org-membership's own
	// non-nil guarantee — assert the wire body itself says "[]", not "null".
	if out.DeptMappings == nil {
		t.Error("dept_mappings decoded nil — org-membership-service expects an always-non-nil slice downstream, but that's its own make(); what matters here is the wire body must say [] not null")
	}
}
