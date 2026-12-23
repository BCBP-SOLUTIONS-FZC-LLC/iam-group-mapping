package domain

import (
	"sort"

	"github.com/google/uuid"
)

// Actor is the authenticated caller of a tenant-admin write, as verified by
// the gateway: the user id and the tenant roles it holds. It drives the
// role-assignment rules below and the write audit log.
type Actor struct {
	UserID string
	Roles  []string
}

// HasRole reports whether a holds the named role (by platform role name string).
func (a Actor) HasRole(roleName string) bool {
	for _, have := range a.Roles {
		if have == roleName {
			return true
		}
	}
	return false
}

// CanManageOwnerMappings reports whether a may grant, change, or remove a
// group mapping to the tenant_owner role. Only an existing tenant_owner may
// confer ownership — a tenant_admin must never be able to escalate itself.
func CanManageOwnerMappings(a Actor) bool {
	return a.HasRole(TenantOwnerRoleName)
}

// CheckOwnerMappingsUnchanged returns ErrRoleAssignmentForbidden unless
// desired maps exactly the same groups — compared by exact stored spelling,
// not case-insensitively — to the tenant_owner role as current does.
//
// ADR-0009 (security-critical): the comparison is now on RoleID (uuid), NOT
// on RoleName. RoleName is never stored in the database; scanTenantRoleMapping
// only populates RoleID from the role_id column. Using RoleName (which is ""
// for every current DB row) would make ownerGroups(current) always return nil,
// letting any non-owner silently delete all owner group mappings.
//
// ownerRoleID is the UUID of the platform-default tenant_owner role, resolved
// from the gm:roles cache before the reconcile lock is taken. If ownerRoleID
// is uuid.Nil (the Catalog client is nil — test mode), the guard is a no-op:
// uuid.Nil can never appear as a valid RoleID (domain.Validate rejects it).
func CheckOwnerMappingsUnchanged(current, desired []GroupTenantRoleMapping, ownerRoleID uuid.UUID) error {
	if ownerRoleID == uuid.Nil {
		// No owner role ID available (test mode / nil catalog) — skip guard.
		return nil
	}
	byKey := make(map[string]bool, len(current))
	for _, m := range current {
		k := TenantRoleKey(m)
		isOwner := m.RoleID == ownerRoleID
		if seenOwner, dup := byKey[k]; dup && (seenOwner || isOwner) {
			return ErrRoleAssignmentForbidden
		}
		byKey[k] = byKey[k] || isOwner
	}
	if !equalStrings(ownerGroupsByID(current, ownerRoleID), ownerGroupsByID(desired, ownerRoleID)) {
		return ErrRoleAssignmentForbidden
	}
	return nil
}

// ownerGroupsByID returns the NFC-normalized group names (case-sensitive,
// trimmed whitespace) that map to ownerRoleID, sorted for deterministic
// comparison. Comparison is on RoleID (uuid) so the guard works correctly on
// rows fetched from the DB, which never have RoleName populated (ADR-0009).
// Note: NormalizeGroupName preserves case — "Owners" and "owners" are distinct.
func ownerGroupsByID(mappings []GroupTenantRoleMapping, ownerRoleID uuid.UUID) []string {
	var out []string
	for _, m := range mappings {
		if m.RoleID == ownerRoleID {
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
