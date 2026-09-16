package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
)

// ProcessedEventsRepository implements port.IdempotencyStore against the
// processed_events table. Unlike the mapping repositories, this table is
// not tenant-scoped and carries no Row-Level Security policy (see
// migrations/0001_init.up.sql), so it uses withPool rather than
// withTenantTx — no GUCSet is ever bound on ctx here, so pgcommon injects
// no GUCs (see tenanttx.go).
//
// consumerName is the per-consumer partition in the composite
// (event_id, consumer) primary key. Each consumer (offboarding_consumer,
// catalog_consumer) is constructed with its own name so their dedup
// namespaces remain independent even if two different event types share a
// UUID (practically impossible but structurally safe).
type ProcessedEventsRepository struct {
	pool         *pgcommon.Pool
	consumerName string
}

var _ port.IdempotencyStore = (*ProcessedEventsRepository)(nil)

// NewProcessedEventsRepository builds a ProcessedEventsRepository.
// consumerName must match one of the service's named consumers
// ("offboarding_consumer" or "catalog_consumer").
func NewProcessedEventsRepository(pool *pgcommon.Pool, consumerName string) *ProcessedEventsRepository {
	return &ProcessedEventsRepository{pool: pool, consumerName: consumerName}
}

// IsProcessed reports whether eventID has already been recorded as
// successfully processed by this consumer.
func (r *ProcessedEventsRepository) IsProcessed(ctx context.Context, eventID uuid.UUID) (bool, error) {
	var exists bool
	err := withPool(ctx, r.pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM processed_events WHERE event_id = $1 AND consumer = $2)`,
			eventID, r.consumerName,
		).Scan(&exists)
	})
	if err != nil {
		return false, fmt.Errorf("check processed_events: %w", err)
	}
	return exists, nil
}

// MarkProcessed records eventID as successfully processed by this
// consumer. It is safe to call more than once for the same eventID: a
// concurrent duplicate insert is silently ignored via ON CONFLICT DO
// NOTHING against the (event_id, consumer) primary key.
func (r *ProcessedEventsRepository) MarkProcessed(ctx context.Context, eventID uuid.UUID) error {
	err := withPool(ctx, r.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO processed_events (event_id, consumer)
			VALUES ($1, $2)
			ON CONFLICT (event_id, consumer) DO NOTHING`,
			eventID, r.consumerName,
		)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark processed_events: %w", err)
	}
	return nil
}

// pruneBatchSize is the sibling reconciler LIMIT (iam-org-membership
// ReconcilerStore.PruneProcessedEvents / iam-realm-provisioner Prune).
const pruneBatchSize = 1000

// CleanupExpired deletes processed_events rows older than retention and
// returns how many were removed — batched-delete pruning against
// processed_at, not a precomputed per-row expiry. Intended to be called
// periodically (see cmd/group-mapping/main.go) to enforce the 8-day
// retention policy. Each batch is capped at pruneBatchSize so a large
// backlog cannot lock the table in one statement.
func (r *ProcessedEventsRepository) CleanupExpired(ctx context.Context, retention time.Duration) (int64, error) {
	var deleted int64
	for {
		n, err := r.Prune(ctx, retention, pruneBatchSize)
		if err != nil {
			return deleted, err
		}
		deleted += int64(n)
		if n < pruneBatchSize {
			return deleted, nil
		}
	}
}

// Prune deletes up to limit processed_events rows older than retention,
// matching iam-org-membership's ReconcilerStore.PruneProcessedEvents
// (subquery + LIMIT, then DELETE … WHERE (event_id, consumer) IN …).
// retention is applied at its exact duration — via make_interval's
// fractional-second "secs" argument — rather than floored to whole days,
// so a sub-day retention (e.g. in a test or a future non-default config)
// is honored precisely instead of silently rounded up to a full day.
func (r *ProcessedEventsRepository) Prune(ctx context.Context, retention time.Duration, limit int) (int, error) {
	if retention <= 0 {
		retention = 24 * time.Hour
	}
	if limit < 1 {
		limit = pruneBatchSize
	}
	var n int
	err := withPool(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM processed_events
			WHERE (event_id, consumer) IN (
				SELECT event_id, consumer FROM processed_events
				WHERE processed_at < now() - make_interval(secs => $1)
				LIMIT $2
			)`, retention.Seconds(), limit)
		if err != nil {
			return err
		}
		n = int(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("prune processed_events: %w", err)
	}
	return n, nil
}
