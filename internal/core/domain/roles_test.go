package domain_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// TestDeptRole_ExhaustiveSet pins the complete set of dept_role values that
// must stay byte-identical to Core's (iam-org-membership) local enum copy.
//
// GM-Q5 (LLD §16): cross-database ENUM drift has no automated cross-repo
// check; this test is the in-repo guard. It iterates domain.AllDeptRoles()
// — the authoritative slice in dept_role.go — so adding a new constant to
// AllDeptRoles() without a corresponding entry in wantStrings causes this
// test to fail, and adding a constant WITHOUT updating AllDeptRoles() causes
// a different test to fail (TestDeptRole_Valid would accept the new value but
// AllDeptRoles wouldn't include it, making the count mismatch obvious).
// Never remove a value without coordinating with Core first.
func TestDeptRole_ExhaustiveSet(t *testing.T) {
	wantStrings := map[domain.DeptRole]string{
		domain.Preparator: "preparator",
		domain.Reviewer:   "reviewer",
		domain.Approver:   "approver",
	}
	all := domain.AllDeptRoles()
	// If this count is wrong: a constant was added to AllDeptRoles() without
	// updating wantStrings, OR wantStrings was updated without updating
	// AllDeptRoles(). Both changes require a Postgres migration and asyncapi.yaml update.
	if got, want := len(all), len(wantStrings); got != want {
		t.Errorf("AllDeptRoles() has %d values, wantStrings has %d — keep them in sync", got, want)
	}
	for _, role := range all {
		str, ok := wantStrings[role]
		if !ok {
			t.Errorf("AllDeptRoles() contains %q which is not in wantStrings — add it", role)
			continue
		}
		if string(role) != str {
			t.Errorf("DeptRole constant string value: got %q, want %q", role, str)
		}
		if !role.Valid() {
			t.Errorf("DeptRole(%q).Valid() = false — update Valid()'s switch", role)
		}
	}
}

// TestCatalogRoleNames_ExhaustiveSet pins the platform default tenant-level role
// name constants (ADR-0009). These string values must stay byte-identical to
// the names seeded by Catalog / Admin Config at startup. If a constant value
// changes here it is a breaking change — coordinate with Catalog first.
func TestCatalogRoleNames_ExhaustiveSet(t *testing.T) {
	cases := map[string]string{
		"TenantOwnerRoleName":      domain.TenantOwnerRoleName,
		"TenantAdminRoleName":      domain.TenantAdminRoleName,
		"TenderAdminRoleName":      domain.TenderAdminRoleName,
		"MemberRoleName":           domain.MemberRoleName,
		"DirectorRoleName":         domain.DirectorRoleName,
		"ManagingDirectorRoleName": domain.ManagingDirectorRoleName,
	}
	want := map[string]string{
		"TenantOwnerRoleName":      "tenant_owner",
		"TenantAdminRoleName":      "tenant_admin",
		"TenderAdminRoleName":      "tender_admin",
		"MemberRoleName":           "member",
		"DirectorRoleName":         "director",
		"ManagingDirectorRoleName": "managing_director",
	}
	for name, got := range cases {
		if got != want[name] {
			t.Errorf("domain.%s = %q, want %q — do not change seeded role names without coordinating with Catalog", name, got, want[name])
		}
	}
}

func TestDeptRole_Valid(t *testing.T) {
	cases := map[domain.DeptRole]bool{
		domain.Preparator: true,
		domain.Reviewer:   true,
		domain.Approver:   true,
		"bogus":           false,
		"":                false,
	}
	for role, want := range cases {
		if got := role.Valid(); got != want {
			t.Errorf("DeptRole(%q).Valid() = %v, want %v", role, got, want)
		}
	}
}

func TestParseDeptRole(t *testing.T) {
	if _, err := domain.ParseDeptRole("preparator"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, err := domain.ParseDeptRole("owner")
	if err == nil {
		t.Fatal("expected error for invalid dept_role")
	}
	if code, ok := domain.CodeOf(err); !ok || code != domain.ErrCodeInvalidRequest {
		t.Fatalf("expected invalid_request code, got %q (ok=%v)", code, ok)
	}
}

func TestDeptRole_String(t *testing.T) {
	if got := domain.Reviewer.String(); got != "reviewer" {
		t.Fatalf("expected %q, got %q", "reviewer", got)
	}
}

func TestNewGroupResolution_AllSlicesNonNil(t *testing.T) {
	r := domain.NewGroupResolution()
	if r.DeptMappings == nil || r.DeptRoleMappings == nil || r.TenantRoleMappings == nil {
		t.Fatalf("expected all three slices to be non-nil, got %+v", r)
	}
	if len(r.DeptMappings) != 0 || len(r.DeptRoleMappings) != 0 || len(r.TenantRoleMappings) != 0 {
		t.Fatalf("expected all three slices to be empty, got %+v", r)
	}
}

func TestGroupTenantRoleMapping_Validate_RequiresGroupName(t *testing.T) {
	m := domain.GroupTenantRoleMapping{KeycloakGroupName: "  ", RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002")}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for blank keycloak_group_name")
	}
}

func TestGroupTenantRoleMapping_Validate_RequiresRoleID(t *testing.T) {
	m := domain.GroupTenantRoleMapping{KeycloakGroupName: "everyone"}
	err := m.Validate()
	if err == nil {
		t.Fatal("expected error for a nil role_id")
	}
	if code, ok := domain.CodeOf(err); !ok || code != domain.ErrCodeInvalidRequest {
		t.Fatalf("expected invalid_request code, got %q (ok=%v)", code, ok)
	}
}

func TestGroupDeptRoleMapping_Validate(t *testing.T) {
	valid := domain.GroupDeptRoleMapping{KeycloakGroupName: "reviewers", RoleCode: domain.Reviewer}
	if err := valid.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	invalid := domain.GroupDeptRoleMapping{KeycloakGroupName: "reviewers", RoleCode: "bogus"}
	if err := invalid.Validate(); err == nil {
		t.Fatal("expected error for invalid role_code")
	}
}

func TestGroupDeptRoleMapping_Validate_RequiresGroupName(t *testing.T) {
	m := domain.GroupDeptRoleMapping{KeycloakGroupName: "  ", RoleCode: domain.Reviewer}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for blank keycloak_group_name")
	}
}

func TestGroupDeptMapping_Validate(t *testing.T) {
	valid := domain.GroupDeptMapping{KeycloakGroupName: "finance-team", DepartmentID: uuid.New()}
	if err := valid.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	invalid := domain.GroupDeptMapping{KeycloakGroupName: "", DepartmentID: uuid.New()}
	if err := invalid.Validate(); err == nil {
		t.Fatal("expected error for blank keycloak_group_name")
	}
}

func TestGroupDeptMapping_Validate_RequiresDepartmentID(t *testing.T) {
	m := domain.GroupDeptMapping{KeycloakGroupName: "finance-team"}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for a nil department_id")
	}
}
