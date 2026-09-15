package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/domain"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// writeRetryOpts is pgcommon's documented high-throughput OLTP preset.
// Deadlock (40P01) and serialization failure (40001) retry with exponential
// backoff + jitter. Matching iam-org-membership / iam-realm-provisioner
// TxRunner; this service has no outbox EventPublisher, so the retry lives
// on withTenantTx itself rather than a separate TxRunner type.
var writeRetryOpts = pgcommon.RetryOptions{
	MaxAttempts:    3,
	InitialWait:    10 * time.Millisecond,
	MaxWait:        500 * time.Millisecond,
	Multiplier:     2.0,
	JitterFraction: 0.25,
}

// withTenantTx runs fn inside a single PostgreSQL transaction with
// app.tenant_id bound, transaction-locally, to tenantID via platform-pgcommon's
// RLS GUC injection (see cmd/group-mapping/main.go's PGBouncerMode:true pool
// config, which forces transaction-local — not session-level — GUC binding on
// every RunInTx call; this is the invariant TestRLS_NoGUCLeakageAcrossPooledConnection
// depends on). This is the ONLY sanctioned way for this codebase's
// repositories to execute tenant-scoped statements.
//
// Contended writes retry via pgcommon.RunInTxWithRetryOpts. Connectivity
// and resource SQLSTATEs are remapped to domain.ErrDBUnavailable so HTTP
// never inspects a raw *pgconn.PgError.
func withTenantTx(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, fn func(ctx context.Context, tx pgx.Tx) error) error {
	ctx = pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID: tenantID.String()})
	return wrapConnErr(pgcommon.RunInTxWithRetryOpts(ctx, pool, pgx.TxOptions{}, writeRetryOpts, fn))
}

// withPool runs fn inside a transaction with no tenant GUC bound. Used by
// processed_events (RLS-exempt, no tenant_id column) so those statements
// still go through pgcommon.RunInTx rather than Pool.WithConn, matching
// iam-realm-provisioner's ProcessedEventsRepository.
func withPool(ctx context.Context, pool *pgcommon.Pool, fn func(pgx.Tx) error) error {
	return wrapConnErr(pgcommon.RunInTx(ctx, pool, pgx.TxOptions{}, func(_ context.Context, tx pgx.Tx) error {
		return fn(tx)
	}))
}

// wrapConnErr converts Postgres connectivity/resource failures into
// domain.ErrDBUnavailable (HTTP 503) so handlers never inspect a raw
// *pgconn.PgError. SQL-protocol errors that are not connectivity/resource
// classes pass through unchanged — matching iam-realm-provisioner.
//
// SQLSTATE class 08 (connection exception), 53 (insufficient resources),
// 57 (operator intervention) and 58 (system error) are remapped here.
// puddle.ErrClosedPool (surfaced by pgxpool on a closed pool —
// pgcommon's own ErrPoolClosed wraps the same underlying value but is
// unexported outside that module) is the other positively-identifiable
// connectivity failure.
//
// Everything else — including a plain Go error a callback returns for its
// own business reasons — passes through unchanged. Defaulting the
// unrecognized case to ErrDBUnavailable would discard the caller's real
// error under a misleading "database unavailable" 503.
func wrapConnErr(err error) error {
	if err == nil {
		return nil
	}
	var de *domain.Error
	if errors.As(err, &de) {
		return err
	}
	if pgcommon.IsConnectionException(err) || pgcommon.IsInsufficientResources(err) || isOperatorOrSystemErrorSQLState(err) || errors.Is(err, puddle.ErrClosedPool) {
		return domain.NewError(domain.ErrCodeDBUnavailable, "database unavailable")
	}
	return err
}

// isOperatorOrSystemErrorSQLState reports whether err is a Postgres error in
// SQLSTATE class 57 (operator intervention) or 58 (system error), other than
// query_canceled (57014). pgcommon v1.3.0 has dedicated helpers for classes
// 08/53 but not these two, so this inspects the structured
// *pgconn.PgError.Code directly — matching pgcommon.IsPgError's own doc
// recommendation — rather than substring-matching the formatted error text,
// which would also match an unrelated PgError whose server-supplied Message
// happens to mention "SQLSTATE 57" or "SQLSTATE 58".
//
// query_canceled is excluded deliberately: it is what Postgres reports when
// PG_STATEMENT_TIMEOUT (dsn.go) cancels an otherwise-healthy query. That is
// a slow-query signal, not a connectivity/resource failure, and remapping
// it to db_unavailable would make an ordinary timeout indistinguishable
// from a real outage in monitoring/alerting.
func isOperatorOrSystemErrorSQLState(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	if pgErr.Code == pgerrcode.QueryCanceled {
		return false
	}
	return strings.HasPrefix(pgErr.Code, "57") || strings.HasPrefix(pgErr.Code, "58")
}
