package domain

import (
	"sort"
)

// Actor is the authenticated caller of a tenant-admin write, as verified by
// the gateway: the user id and the tenant roles it holds. It drives the
// role-assignment rules below and the write audit log.
type Actor struct {
	UserID string
	Roles  []string
}

// HasRole reports whether a holds role r.
func (a Actor) HasRole(r TenantRole) bool {
	for _, have := range a.Roles {
		if have == string(r) {
			return true
		}
	}
	return false
}

// CanManageOwnerMappings reports whether a may grant, change, or remove a
// group mapping to TenantOwner. Group-to-role mappings follow the same
// authorization rules as direct role assignments: only an existing
// tenant_owner may confer ownership. A tenant_admin may assign
// tenant_admin and tender_admin, never tenant_owner — otherwise it could
// map a group it belongs to onto tenant_owner and become owner at its next
// login. (member is never assignable via a group mapping at all, see
// ValidateAssignableTenantRole.)
func CanManageOwnerMappings(a Actor) bool {
	return a.HasRole(TenantOwner)
}

// CheckOwnerMappingsUnchanged returns ErrRoleAssignmentForbidden unless
// desired maps exactly the same groups — compared by exact stored spelling,
// not case-insensitively — to TenantOwner as current does. Exact comparison
// matters: a case-only difference is a retained row whose spelling the
// reconcile UPDATEs, so a case-insensitive guard would let a non-owner
// rewrite an owner mapping's name. Because every GM-5 PUT is a full replacement, a
// non-owner's request must carry the existing tenant_owner mappings through
// untouched: adding one would escalate privilege, and omitting or
// re-roling one would strip an owner.
func CheckOwnerMappingsUnchanged(current, desired []GroupTenantRoleMapping) error {
	// Fail closed on stored rows that fold to the same key (possible only
	// after a Unicode case-folding change) when one of them is an owner:
	// the reconcile repair deletes all but one, and a non-owner must not be
	// the one deciding which owner-adjacent row survives.
	byKey := make(map[string]bool, len(current))
	for _, m := range current {
		k := TenantRoleKey(m)
		if seenOwner, dup := byKey[k]; dup && (seenOwner || m.RoleCode == TenantOwner) {
			return ErrRoleAssignmentForbidden
		}
		byKey[k] = byKey[k] || m.RoleCode == TenantOwner
	}
	if !equalStrings(ownerGroups(current), ownerGroups(desired)) {
		return ErrRoleAssignmentForbidden
	}
	return nil
}

func ownerGroups(mappings []GroupTenantRoleMapping) []string {
	var out []string
	for _, m := range mappings {
		if m.RoleCode == TenantOwner {
			out = append(out, NormalizeGroupName(m.KeycloakGroupName))
		}
	}
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ReconcileSummary counts what a full-replacement reconcile changed, for
// the write audit log.
type ReconcileSummary struct {
	Inserted int
	Updated  int
	Deleted  int
}
