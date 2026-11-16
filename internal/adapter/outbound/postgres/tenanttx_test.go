package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	// Driver-error FIXTURES only (constructing the errors wrapConnErr
	// classifies) — no database access; depguard allows exactly these two in
	// _test.go files.
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/google/uuid"
)

func TestWrapConnErr_NilPassesThrough(t *testing.T) {
	if err := wrapConnErr(nil); err != nil {
		t.Fatalf("wrapConnErr(nil) = %v, want nil", err)
	}
}

func TestWrapConnErr_DomainErrorPassesThrough(t *testing.T) {
	de := domain.ErrInvalidRequest
	got := wrapConnErr(de)
	if got != de {
		t.Fatalf("wrapConnErr(domain error) = %v, want the same pointer", got)
	}
}

func TestWrapConnErr_AvailabilitySQLStateMapsToDBUnavailable(t *testing.T) {
	for _, code := range []string{"08006", "53300", "57P01", "58030"} {
		t.Run(code, func(t *testing.T) {
			got := wrapConnErr(&pgconn.PgError{Code: code, Message: "boom"})
			gotCode, ok := domain.CodeOf(got)
			if !ok || gotCode != domain.ErrCodeDBUnavailable {
				t.Fatalf("wrapConnErr(%s) = %v (code=%q ok=%v), want db_unavailable", code, got, gotCode, ok)
			}
		})
	}
}

func TestWrapConnErr_UniqueViolationMapsToConflict(t *testing.T) {
	got := wrapConnErr(&pgconn.PgError{Code: "23505", Message: "duplicate key"})
	gotCode, ok := domain.CodeOf(got)
	if !ok || gotCode != domain.ErrCodeConflict {
		t.Fatalf("wrapConnErr(23505) = %v (code=%q ok=%v), want mapping_conflict", got, gotCode, ok)
	}
}

// TestWrapConnErr_GenericLockTimeoutMapsToDBUnavailable guards against a
// lock wait outside the reconcile lock (e.g. behind a migration's DDL)
// being reported to callers as their own conflicting write.
func TestWrapConnErr_GenericLockTimeoutMapsToDBUnavailable(t *testing.T) {
	got := wrapConnErr(&pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"})
	gotCode, ok := domain.CodeOf(got)
	if !ok || gotCode != domain.ErrCodeDBUnavailable {
		t.Fatalf("wrapConnErr(55P03) = %v (code=%q ok=%v), want db_unavailable", got, gotCode, ok)
	}
}

func TestWrapConnErr_OtherConstraintPgErrorPassesThrough(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23503", Message: "foreign key violation"}
	got := wrapConnErr(pgErr)
	if got != pgErr {
		t.Fatalf("wrapConnErr(foreign_key_violation) = %v, want the original PgError", got)
	}
}

func TestWrapConnErr_PgxNoRowsPassesThrough(t *testing.T) {
	got := wrapConnErr(pgcommon.ErrNoRows)
	if !errors.Is(got, pgcommon.ErrNoRows) {
		t.Fatalf("wrapConnErr(ErrNoRows) = %v, want ErrNoRows", got)
	}
}

func TestWrapConnErr_ClosedPoolMapsToDBUnavailable(t *testing.T) {
	got := wrapConnErr(puddle.ErrClosedPool)
	gotCode, ok := domain.CodeOf(got)
	if !ok || gotCode != domain.ErrCodeDBUnavailable {
		t.Fatalf("wrapConnErr(ErrClosedPool) = %v (code=%q ok=%v), want db_unavailable", got, gotCode, ok)
	}
}

func TestWrapConnErr_UnknownErrorPassesThrough(t *testing.T) {
	orig := errors.New("dial tcp: connection refused")
	got := wrapConnErr(orig)
	if got != orig {
		t.Fatalf("wrapConnErr(unknown) = %v, want the original error (not remapped)", got)
	}
}

// TestWrapConnErr_TimeoutsMapToRequestTimeout guards the classification of
// a statement_timeout cancellation (57014) and an expired request deadline:
// both are 503 request_timeout — neither a 500 nor db_unavailable, so a
// slow query stays distinguishable from an outage — and keep their cause.
func TestWrapConnErr_TimeoutsMapToRequestTimeout(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}
	for name, in := range map[string]error{
		"query_canceled":    pgErr,
		"deadline exceeded": fmt.Errorf("query: %w", context.DeadlineExceeded),
	} {
		got := wrapConnErr(in)
		if code, _ := domain.CodeOf(got); code != domain.ErrCodeTimeout {
			t.Fatalf("%s: wrapConnErr = %v, want request_timeout", name, got)
		}
		if !errors.Is(got, in) && !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("%s: expected the cause to stay reachable via errors.Is", name)
		}
	}
	var gotPg *pgconn.PgError
	if !errors.As(wrapConnErr(pgErr), &gotPg) || gotPg.Code != "57014" {
		t.Fatal("expected the PgError cause to be reachable via errors.As")
	}
}

// TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText guards against
// substring-matching the formatted error text (which includes the server's
// own Message) instead of the structured Code — a PgError in an unrelated
// class whose Message happens to mention "SQLSTATE 57" must not be
// misclassified as db_unavailable.
func TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23503", Message: "insert violates foreign key constraint (see also SQLSTATE 57P01 in the docs)"}
	got := wrapConnErr(pgErr)
	if got != pgErr {
		t.Fatalf("wrapConnErr(%v) = %v, want the original PgError — classification must use pgErr.Code, not err.Error() text", pgErr, got)
	}
}

func TestWrapConnErr_RetryExhaustedContentionMapsToConflict(t *testing.T) {
	for _, code := range []string{"40P01", "40001"} {
		got := wrapConnErr(fmt.Errorf("transaction failed after 3 attempts: %w", &pgconn.PgError{Code: code}))
		if gotCode, ok := domain.CodeOf(got); !ok || gotCode != domain.ErrCodeConflict {
			t.Fatalf("wrapConnErr(%s) = %v (code=%q ok=%v), want mapping_conflict", code, got, gotCode, ok)
		}
	}
}

// TestWrapConnErr_DeadlineDuringRetryBackoffIsATimeout: when the deadline
// expires during a retry backoff, pgcommon wraps both ctx.Err() and the last
// deadlock. That request timed out (503), it is not a conflict (409).
func TestWrapConnErr_DeadlineDuringRetryBackoffIsATimeout(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
	err := fmt.Errorf("pgcommon: retry wait after attempt 2 interrupted: %w (last error: %w)", context.DeadlineExceeded, deadlock)
	gotCode, ok := domain.CodeOf(wrapConnErr(err))
	if !ok || gotCode != domain.ErrCodeTimeout {
		t.Fatalf("wrapConnErr(deadline + deadlock) code=%q ok=%v, want request_timeout", gotCode, ok)
	}
	// A deadlock that exhausted the retries without a deadline stays a conflict.
	if gotCode, ok = domain.CodeOf(wrapConnErr(deadlock)); !ok || gotCode != domain.ErrCodeConflict {
		t.Fatalf("wrapConnErr(deadlock) code=%q ok=%v, want mapping_conflict", gotCode, ok)
	}
}

// TestStoredGroupKeys_UnknownTable verifies that an unrecognized table name
// returns an error immediately without touching the transaction.
func TestStoredGroupKeys_UnknownTable(t *testing.T) {
	_, err := storedGroupKeys(context.Background(), nil, "bogus_table", uuid.New())
	if err == nil || !strings.Contains(err.Error(), "unknown table") {
		t.Fatalf("expected an unknown-table error, got %v", err)
	}
}
