package domain_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

func TestGroupKey_FoldsUnicodeCaseAndNormalizes(t *testing.T) {
	for _, pair := range [][2]string{
		{"Admins", "admins"},
		{"ÄPFEL", "äpfel"},
		{"Straße", "STRASSE"},
		{" équipe ", "Équipe"},
	} {
		if domain.GroupKey(pair[0]) != domain.GroupKey(pair[1]) {
			t.Errorf("GroupKey(%q)=%q != GroupKey(%q)=%q", pair[0], domain.GroupKey(pair[0]), pair[1], domain.GroupKey(pair[1]))
		}
	}
	if domain.GroupKey("admins") == domain.GroupKey("admin") {
		t.Error("distinct names must not share a key")
	}
}

// Every mapping type rejects a group name carrying a NUL byte or longer
// than 255 bytes with invalid_request (EDGE-08/EDGE-09), before it can
// reach the driver.
func TestValidate_RejectsNullByteAndOverlongGroupNames(t *testing.T) {
	dept := uuid.New()
	for name, groupName := range map[string]string{
		"null byte": "admins\x00",
		"too long":  strings.Repeat("a", 256),
	} {
		t.Run(name, func(t *testing.T) {
			for kind, err := range map[string]error{
				"dept_role":   domain.GroupDeptRoleMapping{KeycloakGroupName: groupName, RoleCode: domain.Reviewer}.Validate(),
				"tenant_role": domain.GroupTenantRoleMapping{KeycloakGroupName: groupName, RoleID: uuid.MustParse("00000001-0000-0000-0000-000000000002")}.Validate(),
				"dept":        domain.GroupDeptMapping{KeycloakGroupName: groupName, DepartmentID: dept}.Validate(),
			} {
				if code, _ := domain.CodeOf(err); code != domain.ErrCodeInvalidRequest {
					t.Errorf("%s: Validate() = %v, want invalid_request", kind, err)
				}
			}
		})
	}
	if err := (domain.GroupDeptMapping{KeycloakGroupName: strings.Repeat("a", 255), DepartmentID: dept}).Validate(); err != nil {
		t.Fatalf("a 255-byte name is within the limit, got %v", err)
	}
}
