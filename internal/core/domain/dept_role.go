package domain

import "fmt"

// DeptRole is the role a group maps a member into within a department.
type DeptRole string

const (
	// Preparator drafts records for later review.
	Preparator DeptRole = "preparator"
	// Reviewer checks a preparator's work before approval.
	Reviewer DeptRole = "reviewer"
	// Approver gives final sign-off within a department.
	Approver DeptRole = "approver"
)

// AllDeptRoles returns every defined DeptRole value in declaration order.
// This is the authoritative list — keep it in step with the const block above
// and with Core's (iam-org-membership) local dept_role Postgres enum.
// GM-Q5: TestDeptRole_ExhaustiveSet iterates this slice; adding a new
// constant here without updating Valid() will cause that test to fail.
func AllDeptRoles() []DeptRole {
	return []DeptRole{Preparator, Reviewer, Approver}
}

// Valid reports whether r is one of the defined DeptRole values.
func (r DeptRole) Valid() bool {
	switch r {
	case Preparator, Reviewer, Approver:
		return true
	default:
		return false
	}
}

func (r DeptRole) String() string { return string(r) }

// ParseDeptRole validates and converts a raw string into a DeptRole,
// returning an invalid_request domain error if s is not a recognized value.
func ParseDeptRole(s string) (DeptRole, error) {
	r := DeptRole(s)
	if !r.Valid() {
		return "", NewError(ErrCodeInvalidRequest, fmt.Sprintf("invalid dept_role %q", s))
	}
	return r, nil
}
