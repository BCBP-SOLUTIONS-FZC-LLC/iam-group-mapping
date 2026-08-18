package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/pgcommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// consumerName identifies this service's one consumer in processed_events'
// composite (event_id, consumer) key. Hardcoded, not a constructor
// parameter, because this service has exactly one consumer today — adding
// a second one is exactly the case the composite key (rather than a bare
// UNIQUE(event_id)) exists to support without a schema change.
const consumerName = "offboarding_consumer"

// ProcessedEventsRepository implements port.IdempotencyStore against the
// processed_events table. Unlike the mapping repositories, this table is
// not tenant-scoped and carries no Row-Level Security policy (see
// migrations/0006_processed_events.up.sql), so it uses WithConn directly
// rather than going through withTenantTx — no GUCSet is ever bound on ctx
// here, so pgcommon injects no GUCs (see tenanttx.go).
type ProcessedEventsRepository struct {
	pool *pgcommon.Pool
}

var _ port.IdempotencyStore = (*ProcessedEventsRepository)(nil)

// NewProcessedEventsRepository builds a ProcessedEventsRepository.
func NewProcessedEventsRepository(pool *pgcommon.Pool) *ProcessedEventsRepository {
	return &ProcessedEventsRepository{pool: pool}
}

// IsProcessed reports whether eventID has already been recorded as
// successfully processed by this consumer.
func (r *ProcessedEventsRepository) IsProcessed(ctx context.Context, eventID uuid.UUID) (bool, error) {
	var exists bool
	err := r.pool.WithConn(ctx, func(ctx context.Context, conn *pgxpool.Conn) error {
		return conn.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM processed_events WHERE event_id = $1 AND consumer = $2)`,
			eventID, consumerName,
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
	err := r.pool.WithConn(ctx, func(ctx context.Context, conn *pgxpool.Conn) error {
		_, err := conn.Exec(ctx, `
			INSERT INTO processed_events (event_id, consumer, processed_at)
			VALUES ($1, $2, now())
			ON CONFLICT (event_id, consumer) DO NOTHING`,
			eventID, consumerName,
		)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark processed_events: %w", err)
	}
	return nil
}

// CleanupExpired deletes processed_events rows older than retention and
// returns how many were removed — batched-delete pruning against
// processed_at, not a precomputed per-row expiry. Intended to be called
// periodically (see cmd/group-mapping/main.go) to enforce the 8-day
// retention policy.
func (r *ProcessedEventsRepository) CleanupExpired(ctx context.Context, retention time.Duration) (int64, error) {
	var deleted int64
	err := r.pool.WithConn(ctx, func(ctx context.Context, conn *pgxpool.Conn) error {
		tag, err := conn.Exec(ctx,
			`DELETE FROM processed_events WHERE processed_at < now() - $1::interval`,
			fmt.Sprintf("%d seconds", int64(retention.Seconds())),
		)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("cleanup processed_events: %w", err)
	}
	return deleted, nil
}
