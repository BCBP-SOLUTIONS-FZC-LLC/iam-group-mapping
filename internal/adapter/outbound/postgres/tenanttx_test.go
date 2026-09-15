package postgres

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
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

func TestWrapConnErr_ConstraintPgErrorPassesThrough(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23505", Message: "duplicate key"}
	got := wrapConnErr(pgErr)
	if got != pgErr {
		t.Fatalf("wrapConnErr(unique_violation) = %v, want the original PgError", got)
	}
}

func TestWrapConnErr_PgxNoRowsPassesThrough(t *testing.T) {
	got := wrapConnErr(pgx.ErrNoRows)
	if !errors.Is(got, pgx.ErrNoRows) {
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

// TestWrapConnErr_QueryCanceledPassesThrough guards against conflating
// query_canceled (57014, SQLSTATE class 57 — "operator intervention") with
// a genuine connectivity/resource failure. 57014 is what Postgres reports
// when PG_STATEMENT_TIMEOUT (dsn.go) cancels an otherwise-healthy query —
// a slow-query signal, not an outage — so it must pass through unchanged
// rather than being remapped to db_unavailable, which would make an
// ordinary timeout indistinguishable from a real outage in monitoring.
func TestWrapConnErr_QueryCanceledPassesThrough(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}
	got := wrapConnErr(pgErr)
	if got != pgErr {
		t.Fatalf("wrapConnErr(query_canceled) = %v, want the original PgError (not remapped to db_unavailable)", got)
	}
}

// TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText guards against
// substring-matching the formatted error text (which includes the server's
// own Message) instead of the structured Code — a PgError in an unrelated
// class whose Message happens to mention "SQLSTATE 57" must not be
// misclassified as db_unavailable.
func TestWrapConnErr_ClassifiesByStructuredCodeNotMessageText(t *testing.T) {
	pgErr := &pgconn.PgError{Code: "23505", Message: "duplicate key violates unique constraint (see also SQLSTATE 57P01 in the docs)"}
	got := wrapConnErr(pgErr)
	if got != pgErr {
		t.Fatalf("wrapConnErr(%v) = %v, want the original PgError — classification must use pgErr.Code, not err.Error() text", pgErr, got)
	}
}
