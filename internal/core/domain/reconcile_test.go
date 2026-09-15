package domain_test

import (
	"sort"
	"testing"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
)

func TestReconcile_RetainInsertDelete(t *testing.T) {
	// Current: A, B, C. Desired: A, C, D.
	// Expected: retain A, retain C, insert D, delete B.
	current := []string{"A", "B", "C"}
	desired := []string{"A", "C", "D"}

	toInsert, toDelete := domain.Reconcile(current, desired, func(s string) string { return s })

	if len(toInsert) != 1 || toInsert[0] != "D" {
		t.Fatalf("expected toInsert = [D], got %v", toInsert)
	}
	if len(toDelete) != 1 || toDelete[0] != "B" {
		t.Fatalf("expected toDelete = [B], got %v", toDelete)
	}
}

func TestReconcile_EmptyDesired_DeletesEverything(t *testing.T) {
	current := []string{"A", "B"}
	var desired []string

	toInsert, toDelete := domain.Reconcile(current, desired, func(s string) string { return s })

	if len(toInsert) != 0 {
		t.Fatalf("expected no inserts, got %v", toInsert)
	}
	sort.Strings(toDelete)
	if len(toDelete) != 2 || toDelete[0] != "A" || toDelete[1] != "B" {
		t.Fatalf("expected toDelete = [A B], got %v", toDelete)
	}
}

func TestReconcile_EmptyCurrent_InsertsEverything(t *testing.T) {
	var current []string
	desired := []string{"A", "B"}

	toInsert, toDelete := domain.Reconcile(current, desired, func(s string) string { return s })

	if len(toDelete) != 0 {
		t.Fatalf("expected no deletes, got %v", toDelete)
	}
	sort.Strings(toInsert)
	if len(toInsert) != 2 || toInsert[0] != "A" || toInsert[1] != "B" {
		t.Fatalf("expected toInsert = [A B], got %v", toInsert)
	}
}

func TestReconcile_IdenticalSets_NoChanges(t *testing.T) {
	current := []string{"A", "B", "C"}
	desired := []string{"A", "B", "C"}

	toInsert, toDelete := domain.Reconcile(current, desired, func(s string) string { return s })

	if len(toInsert) != 0 || len(toDelete) != 0 {
		t.Fatalf("expected no changes, got insert=%v delete=%v", toInsert, toDelete)
	}
}

func TestReconcile_IsIdempotent(t *testing.T) {
	current := []string{"A", "B", "C"}
	desired := []string{"A", "C", "D"}

	toInsert1, toDelete1 := domain.Reconcile(current, desired, func(s string) string { return s })
	// Applying the reconcile result conceptually yields `desired` as the
	// new current state; reconciling desired against itself must be a
	// strict no-op, which is what makes repeated identical PUTs safe.
	toInsert2, toDelete2 := domain.Reconcile(desired, desired, func(s string) string { return s })

	if len(toInsert1) == 0 && len(toDelete1) == 0 {
		t.Fatalf("expected first reconcile to produce changes")
	}
	if len(toInsert2) != 0 || len(toDelete2) != 0 {
		t.Fatalf("expected second reconcile (against itself) to be a no-op, got insert=%v delete=%v", toInsert2, toDelete2)
	}
}

func TestReconcile_DuplicateKeysInCurrent_KeyedByLastWriterButNoPanic(t *testing.T) {
	type item struct {
		key   string
		value int
	}
	current := []item{{"A", 1}, {"A", 2}}
	desired := []item{{"A", 0}}

	toInsert, toDelete := domain.Reconcile(current, desired, func(i item) string { return i.key })

	if len(toInsert) != 0 || len(toDelete) != 0 {
		t.Fatalf("expected key A to be retained regardless of duplicates, got insert=%v delete=%v", toInsert, toDelete)
	}
}
