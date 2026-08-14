package domain_test

import (
	"errors"
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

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

func TestParseTenantRole(t *testing.T) {
	role, err := domain.ParseTenantRole("tenant_admin")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if role != domain.TenantAdmin {
		t.Fatalf("expected TenantAdmin, got %q", role)
	}

	_, err = domain.ParseTenantRole("ceo")
	if err == nil {
		t.Fatal("expected error for invalid role_code")
	}
	if code, ok := domain.CodeOf(err); !ok || code != domain.ErrCodeInvalidRequest {
		t.Fatalf("expected invalid_request code, got %q (ok=%v)", code, ok)
	}
}

func TestTenantRole_String(t *testing.T) {
	if got := domain.TenantAdmin.String(); got != "tenant_admin" {
		t.Fatalf("expected %q, got %q", "tenant_admin", got)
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

func TestTenantRole_Valid(t *testing.T) {
	cases := map[domain.TenantRole]bool{
		domain.TenantOwner: true,
		domain.TenantAdmin: true,
		domain.TenderAdmin: true,
		domain.Member:      true,
		"bogus":            false,
	}
	for role, want := range cases {
		if got := role.Valid(); got != want {
			t.Errorf("TenantRole(%q).Valid() = %v, want %v", role, got, want)
		}
	}
}

func TestValidateAssignableTenantRole_RejectsMember(t *testing.T) {
	err := domain.ValidateAssignableTenantRole(domain.Member)
	if err == nil {
		t.Fatal("expected error assigning member role via group mapping")
	}
	if !errors.Is(err, domain.ErrInvalidRole) {
		t.Fatalf("expected ErrInvalidRole, got %v", err)
	}
	code, ok := domain.CodeOf(err)
	if !ok || code != domain.ErrCodeInvalidRole {
		t.Fatalf("expected invalid_role code, got %q (ok=%v)", code, ok)
	}
}

func TestValidateAssignableTenantRole_AllowsNonMember(t *testing.T) {
	for _, role := range []domain.TenantRole{domain.TenantOwner, domain.TenantAdmin, domain.TenderAdmin} {
		if err := domain.ValidateAssignableTenantRole(role); err != nil {
			t.Errorf("unexpected error for role %q: %v", role, err)
		}
	}
}

func TestGroupTenantRoleMapping_Validate_RejectsMember(t *testing.T) {
	m := domain.GroupTenantRoleMapping{GroupName: "tender-admins", TenantRole: domain.Member}
	err := m.Validate()
	if !errors.Is(err, domain.ErrInvalidRole) {
		t.Fatalf("expected ErrInvalidRole, got %v", err)
	}
}

func TestGroupTenantRoleMapping_Validate_RequiresGroupName(t *testing.T) {
	m := domain.GroupTenantRoleMapping{GroupName: "  ", TenantRole: domain.TenantAdmin}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for blank group_name")
	}
}

func TestGroupTenantRoleMapping_Validate_RejectsInvalidRole(t *testing.T) {
	m := domain.GroupTenantRoleMapping{GroupName: "everyone", TenantRole: "ceo"}
	err := m.Validate()
	if err == nil {
		t.Fatal("expected error for an unrecognized tenant role")
	}
	if code, ok := domain.CodeOf(err); !ok || code != domain.ErrCodeInvalidRequest {
		t.Fatalf("expected invalid_request code, got %q (ok=%v)", code, ok)
	}
}

func TestGroupDeptRoleMapping_Validate(t *testing.T) {
	valid := domain.GroupDeptRoleMapping{GroupName: "reviewers", Department: "finance", DeptRole: domain.Reviewer}
	if err := valid.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	invalid := domain.GroupDeptRoleMapping{GroupName: "reviewers", Department: "finance", DeptRole: "bogus"}
	if err := invalid.Validate(); err == nil {
		t.Fatal("expected error for invalid dept_role")
	}
}

func TestGroupDeptRoleMapping_Validate_RequiresGroupName(t *testing.T) {
	m := domain.GroupDeptRoleMapping{GroupName: "  ", Department: "finance", DeptRole: domain.Reviewer}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for blank group_name")
	}
}

func TestGroupDeptRoleMapping_Validate_RequiresDepartment(t *testing.T) {
	m := domain.GroupDeptRoleMapping{GroupName: "reviewers", Department: "  ", DeptRole: domain.Reviewer}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for blank department")
	}
}

func TestGroupDeptMapping_Validate(t *testing.T) {
	valid := domain.GroupDeptMapping{GroupName: "finance-team", Department: "finance"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	invalid := domain.GroupDeptMapping{GroupName: "", Department: "finance"}
	if err := invalid.Validate(); err == nil {
		t.Fatal("expected error for blank group_name")
	}
}

func TestGroupDeptMapping_Validate_RequiresDepartment(t *testing.T) {
	m := domain.GroupDeptMapping{GroupName: "finance-team", Department: "  "}
	if err := m.Validate(); err == nil {
		t.Fatal("expected error for blank department")
	}
}
