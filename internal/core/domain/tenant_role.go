package domain

import "fmt"

// TenantRole is the role a group maps a member into at the tenant level.
type TenantRole string

const (
	// TenantOwner has full, unrestricted control over the tenant.
	TenantOwner TenantRole = "tenant_owner"
	// TenantAdmin administers tenant-level configuration.
	TenantAdmin TenantRole = "tenant_admin"
	// TenderAdmin administers tender/procurement-specific configuration.
	TenderAdmin TenantRole = "tender_admin"
	// Member is the implicit default role every tenant member already
	// holds; it can never be assigned via a group mapping (see
	// ValidateAssignableTenantRole).
	Member TenantRole = "member"
)

// AllTenantRoles returns every defined TenantRole value in declaration order,
// including Member. This is the authoritative list — keep it in step with the
// const block above and with Core's local tenant_role Postgres enum.
// GM-Q5: TestTenantRole_ExhaustiveSet iterates this slice; adding a new
// constant here without updating Valid() will cause that test to fail.
func AllTenantRoles() []TenantRole {
	return []TenantRole{TenantOwner, TenantAdmin, TenderAdmin, Member}
}

// Valid reports whether r is one of the defined TenantRole values.
func (r TenantRole) Valid() bool {
	switch r {
	case TenantOwner, TenantAdmin, TenderAdmin, Member:
		return true
	default:
		return false
	}
}

func (r TenantRole) String() string { return string(r) }

// ParseTenantRole validates and converts a raw string into a TenantRole,
// returning an invalid_request domain error if s is not a recognized value.
// It does NOT enforce the "not assignable via group mapping" rule for
// Member — that is a separate, more specific business rule enforced by
// ValidateAssignableTenantRole, per GM-5's documented invalid_role response.
func ParseTenantRole(s string) (TenantRole, error) {
	r := TenantRole(s)
	if !r.Valid() {
		return "", NewError(ErrCodeInvalidRequest, fmt.Sprintf("invalid role_code %q", s))
	}
	return r, nil
}

// ValidateAssignableTenantRole enforces that a group can never be mapped to
// the implicit "member" tenant role: every tenant member already holds
// Member by default, so assigning it via a group mapping is meaningless and
// rejected with the invalid_role error code (GM-5).
func ValidateAssignableTenantRole(r TenantRole) error {
	if r == Member {
		return ErrInvalidRole
	}
	return nil
}
