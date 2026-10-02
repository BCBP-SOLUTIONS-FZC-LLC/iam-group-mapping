package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/domain"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"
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

// lockTenantTable serializes full-replacement reconciles of one table for
// one tenant. SELECT ... FOR UPDATE alone does not: on a tenant with no
// rows it locks nothing, and under READ COMMITTED a waiter never sees rows
// a concurrent transaction inserted — two concurrent PUTs would either
// merge their desired states or fail with a unique violation. The lock is
// transaction-scoped (released at COMMIT/ROLLBACK), so it is safe under
// PgBouncer transaction pooling, and it is taken before the current-state
// read so that read's snapshot sees the previous writer's committed rows.
func lockTenantTable(ctx context.Context, tx pgcommon.Tx, table string, tenantID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, table+":"+tenantID.String()); err != nil {
		// lock_timeout expiring here means another reconcile of the same
		// tenant+table is in flight — a retryable conflict (409), unlike a
		// lock wait anywhere else (see wrapConnErr).
		if pgcommon.IsLockNotAvailable(err) {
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
// Contended writes retry via pgcommon.RunInTxWithRetryOpts, which also
// applies the pool's statement_timeout / lock_timeout to the transaction
// (pgcommon.Config.StatementTimeout / LockTimeout, SET LOCAL semantics).
// Failures are classified by wrapConnErr.
func withTenantTx(ctx context.Context, pool *pgcommon.Pool, tenantID uuid.UUID, fn func(ctx context.Context, tx pgcommon.Tx) error) error {
	ctx = pgcommon.WithGUCSet(ctx, pgdomain.GUCSet{TenantID: tenantID.String()})
	return wrapConnErr(pgcommon.RunInTxWithRetryOpts(ctx, pool, pgcommon.TxOptions{}, writeRetryOpts, fn))
}

// withPool runs fn inside a transaction with no tenant GUC bound. Used by
// processed_events (RLS-exempt, no tenant_id column) so those statements
// still go through pgcommon.RunInTx rather than Pool.WithConn, matching
// iam-realm-provisioner's ProcessedEventsRepository.
func withPool(ctx context.Context, pool *pgcommon.Pool, fn func(pgcommon.Tx) error) error {
	return wrapConnErr(pgcommon.RunInTx(ctx, pool, pgcommon.TxOptions{}, func(_ context.Context, tx pgcommon.Tx) error {
		return fn(tx)
	}))
}

// wrapConnErr converts Postgres failures into domain errors so handlers
// never inspect a raw driver error. Every classification is pgcommon's
// (pgcommon.Is*): this service never imports pgx / pgconn / pgerrcode.
//
//   - 23505 unique_violation → 409 mapping_conflict: lockTenantTable makes it
//     unreachable for concurrent PUTs, so one here is a genuinely
//     conflicting write.
//   - 40P01 deadlock / 40001 serialization failure → 409 mapping_conflict:
//     reaching here, RunInTxWithRetryOpts already exhausted its attempts.
//   - 57014 query_canceled (statement_timeout) or the request deadline →
//     503 request_timeout: a slow request, not an outage.
//   - classes 08 / 53 / 57 (except 57014) / 58, a 55P03 lock wait OTHER than
//     the reconcile lock (lockTenantTable maps its own to 409 — e.g. a read
//     stuck behind a migration's ACCESS EXCLUSIVE lock), or a closed pool →
//     503 db_unavailable.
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
	switch {
	// The deadline is checked first: when it expires during a retry backoff,
	// pgcommon returns an error wrapping BOTH ctx.Err() and the last
	// deadlock/serialization failure, and that request timed out — it is not
	// a conflict the caller should resolve.
	case pgcommon.IsQueryCanceled(err) || errors.Is(err, context.DeadlineExceeded):
		return domain.WithCause(domain.ErrCodeTimeout, "request timed out", err)
	case pgcommon.IsUniqueViolation(err):
		return domain.WithCause(domain.ErrCodeConflict, "conflicting concurrent write", err)
	case pgcommon.IsDeadlock(err) || pgcommon.IsSerializationFailure(err):
		return domain.WithCause(domain.ErrCodeConflict, "concurrent writes kept conflicting", err)
	case pgcommon.IsConnectionException(err), pgcommon.IsInsufficientResources(err),
		pgcommon.IsOperatorIntervention(err), pgcommon.IsSystemError(err),
		pgcommon.IsLockNotAvailable(err), pgcommon.IsPoolClosed(err):
		return domain.WithCause(domain.ErrCodeDBUnavailable, "database unavailable", err)
	}
	return err
}

// storedGroupKeysSQL holds one fixed query per mapping table, so no table
// name is ever interpolated into SQL.
var storedGroupKeysSQL = map[string]string{
	"group_dept_role_mappings":   `SELECT id, group_key FROM group_dept_role_mappings WHERE tenant_id = $1`,
	"group_tenant_role_mappings": `SELECT id, group_key FROM group_tenant_role_mappings WHERE tenant_id = $1`,
	"group_dept_mappings":        `SELECT id, group_key FROM group_dept_mappings WHERE tenant_id = $1`,
}

// storedGroupKeys returns each row's stored group_key for tenantID in table
// (a fixed, package-internal table name). Reconcile recomputes keys from
// names with the current domain.GroupKey; comparing against what is stored
// lets a retained row whose key would now fold differently (a
// golang.org/x/text Unicode-table change) be rewritten by the UPDATE pass,
// instead of silently no longer matching GM-I1 lookups.
func storedGroupKeys(ctx context.Context, tx pgcommon.Tx, table string, tenantID uuid.UUID) (map[uuid.UUID]string, error) {
	query, ok := storedGroupKeysSQL[table]
	if !ok {
		return nil, fmt.Errorf("stored group keys: unknown table %q", table)
	}
	rows, err := tx.Query(ctx, query, tenantID)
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
