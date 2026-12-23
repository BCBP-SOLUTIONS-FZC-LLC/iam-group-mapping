package domain_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// testOwnerRoleID is the UUID this test uses to represent the tenant_owner
// platform-default role. It is a stable test fixture — it must not equal
// uuid.Nil (which CheckOwnerMappingsUnchanged treats as "guard disabled").
var testOwnerRoleID = uuid.MustParse("00000001-0000-0000-0000-000000000001")
var testAdminRoleID = uuid.MustParse("00000001-0000-0000-0000-000000000002")

func TestCanManageOwnerMappings(t *testing.T) {
	cases := map[string]struct {
		roles []string
		want  bool
	}{
		"tenant_owner":             {[]string{"tenant_owner"}, true},
		"owner and admin":          {[]string{"tenant_admin", "tenant_owner"}, true},
		"tenant_admin":             {[]string{"tenant_admin"}, false},
		"tender_admin":             {[]string{"tender_admin"}, false},
		"no roles":                 {nil, false},
		"owner-like but not exact": {[]string{"Tenant_Owner", "tenant_owner_x"}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := domain.CanManageOwnerMappings(domain.Actor{Roles: tc.roles}); got != tc.want {
				t.Fatalf("CanManageOwnerMappings(%v) = %v, want %v", tc.roles, got, tc.want)
			}
		})
	}
}

func TestCheckOwnerMappingsUnchanged(t *testing.T) {
	// owner() / admin() build mappings keyed on RoleID (uuid), not RoleName —
	// RoleName is not stored in the database (scanTenantRoleMapping never
	// populates it). The guard now compares by RoleID so it functions correctly
	// on "current" rows that have RoleName=="".
	owner := func(g string) domain.GroupTenantRoleMapping {
		return domain.GroupTenantRoleMapping{KeycloakGroupName: g, RoleID: testOwnerRoleID}
	}
	admin := func(g string) domain.GroupTenantRoleMapping {
		return domain.GroupTenantRoleMapping{KeycloakGroupName: g, RoleID: testAdminRoleID}
	}
	current := []domain.GroupTenantRoleMapping{owner("Owners"), admin("admins")}

	cases := map[string]struct {
		desired []domain.GroupTenantRoleMapping
		allowed bool
	}{
		"owner mappings untouched, admins changed": {[]domain.GroupTenantRoleMapping{owner("Owners"), admin("ops")}, true},
		"owner group re-cased only":                {[]domain.GroupTenantRoleMapping{owner("owners")}, false},
		"new owner mapping added":                  {[]domain.GroupTenantRoleMapping{owner("Owners"), owner("admins")}, false},
		"existing admin promoted to owner":         {[]domain.GroupTenantRoleMapping{owner("Owners"), owner("admins")}, false},
		"owner mapping removed":                    {[]domain.GroupTenantRoleMapping{admin("admins")}, false},
		"owner demoted to admin":                   {[]domain.GroupTenantRoleMapping{admin("Owners"), admin("admins")}, false},
		"everything cleared":                       {nil, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := domain.CheckOwnerMappingsUnchanged(current, tc.desired, testOwnerRoleID)
			if tc.allowed && err != nil {
				t.Fatalf("expected allowed, got %v", err)
			}
			if !tc.allowed {
				if code, _ := domain.CodeOf(err); code != domain.ErrCodeRoleAssignmentDenied {
					t.Fatalf("expected role_assignment_forbidden, got %v", err)
				}
			}
		})
	}
}

// TestCheckOwnerMappingsUnchanged_NilOwnerRoleIDIsNoOp verifies that passing
// uuid.Nil as ownerRoleID (the test-mode / nil-catalog sentinel) skips the
// guard entirely and always returns nil — so unit tests that don't wire a
// RolesCatalogClient are unaffected.
func TestCheckOwnerMappingsUnchanged_NilOwnerRoleIDIsNoOp(t *testing.T) {
	current := []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "owners", RoleID: testOwnerRoleID},
	}
	// Even if desired removes the owner mapping, guard is a no-op with uuid.Nil.
	desired := []domain.GroupTenantRoleMapping{}
	if err := domain.CheckOwnerMappingsUnchanged(current, desired, uuid.Nil); err != nil {
		t.Fatalf("uuid.Nil ownerRoleID must be a no-op, got %v", err)
	}
}

func TestIsClientError(t *testing.T) {
	for _, code := range []string{domain.ErrCodeInvalidRole, domain.ErrCodeInvalidRequest, domain.ErrCodeDepartmentNotInCatalog, domain.ErrCodeConflict, domain.ErrCodeRoleAssignmentDenied} {
		if !domain.IsClientError(domain.NewError(code, "x")) {
			t.Errorf("%s: expected a client error", code)
		}
	}
	for _, err := range []error{domain.ErrDBUnavailable, domain.ErrCatalogUnavailable, domain.NewError(domain.ErrCodeTimeout, "x"), errors.New("boom")} {
		if domain.IsClientError(err) {
			t.Errorf("%v: expected a server-side error", err)
		}
	}
}

func TestCheckOwnerMappingsUnchanged_FoldCollisionWithOwnerFailsClosed(t *testing.T) {
	// Two current rows whose group_key (domain.TenantRoleKey → domain.GroupKey)
	// fold to the same value — one is an owner row. Even before the guard
	// compares current vs desired, the duplicate-detection loop must return
	// ErrRoleAssignmentForbidden.
	current := []domain.GroupTenantRoleMapping{
		{KeycloakGroupName: "Straße", RoleID: testAdminRoleID},
		{KeycloakGroupName: "STRASSE", RoleID: testOwnerRoleID},
	}
	desired := []domain.GroupTenantRoleMapping{{KeycloakGroupName: "STRASSE", RoleID: testOwnerRoleID}}
	if err := domain.CheckOwnerMappingsUnchanged(current, desired, testOwnerRoleID); !errors.Is(err, domain.ErrRoleAssignmentForbidden) {
		t.Fatalf("expected a non-owner to be refused on an owner fold collision, got %v", err)
	}
}

func TestErrorWithCause_UnwrapsButHidesCause(t *testing.T) {
	cause := errors.New("pg: SQLSTATE 08006")
	err := domain.WithCause(domain.ErrCodeDBUnavailable, "database unavailable", cause)
	if !errors.Is(err, cause) {
		t.Fatal("expected the cause to be reachable via errors.Is")
	}
	if err.Error() != "database unavailable" {
		t.Fatalf("Error() must not include the cause, got %q", err.Error())
	}
}
