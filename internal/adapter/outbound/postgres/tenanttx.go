package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"

	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/domain"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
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

// Default per-transaction timeouts, applied via set_config(..., true) — the
// SET LOCAL equivalent — at the start of every withTenantTx transaction.
// Transaction-local settings are the only form that is both honored behind
// PgBouncer transaction pooling (startup `options=-c ...` parameters are
// dropped or rejected there) and independent of whether DATABASE_URL or
// PG_* assembled the DSN.
const (
	DefaultStatementTimeout = 5 * time.Second
	DefaultLockTimeout      = 3 * time.Second
)

var (
	statementTimeoutMs atomic.Int64
	lockTimeoutMs      atomic.Int64
)

func init() {
	statementTimeoutMs.Store(DefaultStatementTimeout.Milliseconds())
	lockTimeoutMs.Store(DefaultLockTimeout.Milliseconds())
}

// SetTxTimeouts overrides the per-transaction statement_timeout and
// lock_timeout withTenantTx applies. A non-positive value disables that
// timeout (Postgres treats 0 as "no limit"). Called once from main() with
// PG_STATEMENT_TIMEOUT / PG_LOCK_TIMEOUT before any repository is used.
func SetTxTimeouts(statement, lock time.Duration) {
	statementTimeoutMs.Store(max(statement.Milliseconds(), 0))
	lockTimeoutMs.Store(max(lock.Milliseconds(), 0))
}

func applyTxTimeouts(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT set_config('statement_timeout', $1, true), set_config('lock_timeout', $2, true)`,
		fmt.Sprintf("%dms", statementTimeoutMs.Load()), fmt.Sprintf("%dms", lockTimeoutMs.Load()))
	if err != nil {
		return fmt.Errorf("apply transaction timeouts: %w", err)
	}
	return nil
}

// lockTenantTable serializes full-replacement reconciles of one table for
// one tenant. SELECT ... FOR UPDATE alone does not: on a tenant with no
// rows it locks nothing, and under READ COMMITTED a waiter never sees rows
// a concurrent transaction inserted — two concurrent PUTs would either
// merge their desired states or fail with a unique violation. The lock is
// transaction-scoped (released at COMMIT/ROLLBACK), so it is safe under
// PgBouncer transaction pooling, and it is taken before the current-state
// read so that read's snapshot sees the previous writer's committed rows.
func lockTenantTable(ctx context.Context, tx pgx.Tx, table string, tenantID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, table+":"+tenantID.String()); err != nil {
		// lock_timeout expiring here means another reconcile of the same
		// tenant+table is in flight — a retryable conflict (409), unlike a
		// lock wait anywhere else (see wrapConnErr).
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable {
			return domain.WithCause(domain.ErrCodeConflict, "another write to this tenant's mappings is in progress", err)
		}
		return fmt.Errorf("lock %s for tenant: %w", table, err)
	}
	return nil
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
	return wrapConnErr(pgcommon.RunInTxWithRetryOpts(ctx, pool, pgx.TxOptions{}, writeRetryOpts, func(ctx context.Context, tx pgx.Tx) error {
		if err := applyTxTimeouts(ctx, tx); err != nil {
			return err
		}
		return fn(ctx, tx)
	}))
}

// withPool runs fn inside a transaction with no tenant GUC bound. Used by
// processed_events (RLS-exempt, no tenant_id column) so those statements
// still go through pgcommon.RunInTx rather than Pool.WithConn, matching
// iam-realm-provisioner's ProcessedEventsRepository.
func withPool(ctx context.Context, pool *pgcommon.Pool, fn func(pgx.Tx) error) error {
	return wrapConnErr(pgcommon.RunInTx(ctx, pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		if err := applyTxTimeouts(ctx, tx); err != nil {
			return err
		}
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
// puddle.ErrClosedPool is the other positively-identifiable connectivity
// failure: pgcommon.RunInTx begins transactions on the underlying pgxpool
// directly (it never checks pgcommon's own closed flag or returns
// ErrPoolClosed), so a request reaching the repositories after shutdown
// closed the pool surfaces as puddle's error.
//
// A deadlock (40P01) or serialization failure (40001) reaching here has
// already exhausted RunInTxWithRetryOpts' attempts — sustained contention,
// which the caller can retry: 409 mapping_conflict, not a 500.
//
// A unique_violation (23505) becomes domain.ErrCodeConflict (HTTP 409):
// lockTenantTable makes it unreachable for concurrent PUTs, so one here
// means a genuinely conflicting write. lock_not_available (55P03) reaching
// here is a lock wait OTHER than the reconcile lock (which lockTenantTable
// maps to a 409 itself) — e.g. a read stuck behind a migration's ACCESS
// EXCLUSIVE lock — so it is a database-side stall, db_unavailable (503),
// visible to 5xx alerting rather than blamed on the caller.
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
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
		return domain.WithCause(domain.ErrCodeConflict, "conflicting concurrent write", err)
	}
	if errors.As(err, &pgErr) && (pgErr.Code == pgerrcode.DeadlockDetected || pgErr.Code == pgerrcode.SerializationFailure) {
		return domain.WithCause(domain.ErrCodeConflict, "concurrent writes kept conflicting", err)
	}
	// A statement_timeout cancellation (57014) or the request's own deadline
	// expiring is a timeout, not an outage and not a server bug: 503
	// request_timeout (the same status gincommon's TimeoutMiddleware uses),
	// distinguishable from db_unavailable in monitoring.
	if (errors.As(err, &pgErr) && pgErr.Code == pgerrcode.QueryCanceled) || errors.Is(err, context.DeadlineExceeded) {
		return domain.WithCause(domain.ErrCodeTimeout, "request timed out", err)
	}
	if pgcommon.IsConnectionException(err) || (errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable) || pgcommon.IsInsufficientResources(err) || isOperatorOrSystemErrorSQLState(err) || errors.Is(err, puddle.ErrClosedPool) {
		return domain.WithCause(domain.ErrCodeDBUnavailable, "database unavailable", err)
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
// the per-transaction statement_timeout (applyTxTimeouts) cancels an
// otherwise-healthy query — a slow-query signal, not a connectivity/resource
// failure. wrapConnErr maps it to request_timeout instead, so it stays
// distinguishable from a real outage in monitoring/alerting.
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

// storedGroupKeys returns each row's stored group_key for tenantID in table
// (a fixed, package-internal table name). Reconcile recomputes keys from
// names with the current domain.GroupKey; comparing against what is stored
// lets a retained row whose key would now fold differently (a
// golang.org/x/text Unicode-table change) be rewritten by the UPDATE pass,
// instead of silently no longer matching GM-I1 lookups.
func storedGroupKeys(ctx context.Context, tx pgx.Tx, table string, tenantID uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := tx.Query(ctx, `SELECT id, group_key FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id = $1`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("read stored group keys: %w", err)
	}
	defer rows.Close()
	keys := make(map[uuid.UUID]string)
	for rows.Next() {
		var id uuid.UUID
		var key string
		if err := rows.Scan(&id, &key); err != nil {
			return nil, fmt.Errorf("scan stored group key: %w", err)
		}
		keys[id] = key
	}
	return keys, rows.Err()
}

// preferRequestedSpelling stably moves current rows whose stored name
// exactly matches a desired row's name to the front. domain.Reconcile (and
// each repository's currentByKey) keeps the first of several rows sharing a
// key, so when a Unicode-table change makes two stored rows fold together,
// the survivor is the one the request actually names — not merely the
// oldest.
func preferRequestedSpelling[T any](current, desired []T, name func(T) string) []T {
	wanted := make(map[string]struct{}, len(desired))
	for _, d := range desired {
		wanted[name(d)] = struct{}{}
	}
	out := make([]T, 0, len(current))
	var rest []T
	for _, c := range current {
		if _, ok := wanted[name(c)]; ok {
			out = append(out, c)
		} else {
			rest = append(rest, c)
		}
	}
	return append(out, rest...)
}
