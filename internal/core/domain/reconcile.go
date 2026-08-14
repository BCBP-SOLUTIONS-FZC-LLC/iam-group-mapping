package domain

// Reconcile computes the minimal set of changes needed to turn current
// into desired, using key to determine identity. Entries whose key is
// present in both current and desired are considered unchanged and are
// returned in neither slice ("retained"); entries in desired with no
// matching key in current are returned in toInsert; entries in current
// with no matching key in desired are returned in toDelete.
//
// This is the full-replacement reconcile algorithm used by every PUT
// endpoint (GM-2, GM-4, GM-5): the request body is the complete desired
// state, and applying {toInsert, toDelete} against current, atomically and
// within a single transaction, makes the persisted state exactly equal to
// desired. Calling Reconcile twice with the same current/desired pair
// yields the same result, so repeated identical PUTs are idempotent.
func Reconcile[T any](current, desired []T, key func(T) string) (toInsert, toDelete []T) {
	currentByKey := make(map[string]T, len(current))
	for _, c := range current {
		currentByKey[key(c)] = c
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
