package domain

// Reconcile computes the minimal set of changes needed to turn current
// into desired, using key to determine identity. Entries whose key is
// present in both current and desired are considered unchanged and are
// returned in neither slice ("retained"); entries in desired with no
// matching key in current are returned in toInsert; entries in current
// with no matching key in desired are returned in toDelete, as are all but
// the first of several current entries sharing a key.
//
// This is the full-replacement reconcile algorithm used by every PUT
// endpoint (GM-2, GM-4, GM-5): the request body is the complete desired
// state, and applying {toInsert, toDelete} against current, atomically and
// within a single transaction, makes the persisted state exactly equal to
// desired. Calling Reconcile twice with the same current/desired pair
// yields the same result, so repeated identical PUTs are idempotent.
func Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T) {
	// Two current rows can share a key when the key function's output
	// changed after they were stored (a Unicode case-folding table update
	// can make two once-distinct names fold together). Only the first is
	// retained; the rest are deleted — otherwise they would be shadowed by
	// the map, never deleted by any PUT, and a key rewrite of the retained
	// row would collide with them on the unique index forever.
	currentByKey := make(map[string]T, len(current))
	for _, c := range current {
		k := key(c)
		if _, dup := currentByKey[k]; dup {
			toDelete = append(toDelete, c)
			continue
		}
		currentByKey[k] = c
	}

	desiredKeys := make(map[string]struct{}, len(desired))
	for _, d := range desired {
		k := key(d)
		desiredKeys[k] = struct{}{}
		if _, exists := currentByKey[k]; !exists {
			toInsert = append(toInsert, d)
		}
	}

	for k, c := range currentByKey {
		if _, wanted := desiredKeys[k]; !wanted {
			toDelete = append(toDelete, c)
		}
	}

	return toInsert, toDelete
}

// CheckDistinctKeys returns invalid_request if two entries of desired share
// a reconcile key. Reconcile and the per-table UPDATE passes assume at most
// one desired row per key: with two, UPDATE ... FROM unnest() applies an
// arbitrary one of them, and the GM-5 owner guard can be satisfied by one
// entry while the other re-roles the same group. The HTTP DTOs reject
// duplicates first with a friendlier message; this is the invariant's
// home, so no other caller of the service can bypass it.
func CheckDistinctKeys[T any](desired []T, key func(T) string) error {
	seen := make(map[string]struct{}, len(desired))
	for _, d := range desired {
		k := key(d)
		if _, dup := seen[k]; dup {
			return NewError(ErrCodeInvalidRequest, "duplicate group mapping in request")
		}
		seen[k] = struct{}{}
	}
	return nil
}

// DeptRoleKey is group_dept_role_mappings' natural key (GDRM-1), built on
// GroupKey; TenantRoleKey and DeptKey are the other two tables'.
func DeptRoleKey(m GroupDeptRoleMapping) string { return GroupKey(m.KeycloakGroupName) }

// TenantRoleKey — see DeptRoleKey.
func TenantRoleKey(m GroupTenantRoleMapping) string { return GroupKey(m.KeycloakGroupName) }

// DeptKey — see DeptRoleKey. A group may map to several departments, so
// the department is part of the key.
func DeptKey(m GroupDeptMapping) string {
	return GroupKey(m.KeycloakGroupName) + "\x00" + m.DepartmentID.String()
}
