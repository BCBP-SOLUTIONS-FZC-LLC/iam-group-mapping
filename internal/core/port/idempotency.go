package port

import (
	"context"

	"github.com/google/uuid"
)

// IdempotencyStore is the persistence port backing the processed_events
// table, used to make TenantMembershipsPurged event handling safe under
// at-least-once delivery and consumer retries.
//
// The store is deliberately split into a read (IsProcessed) and a write
// (MarkProcessed) rather than a single atomic claim-then-process call: the
// underlying cascade delete is itself idempotent, so correctness never
// depends on the idempotency record, only efficiency and audit. A record
// is written only AFTER the cascade has fully succeeded. This ordering
// matters — if a delivery is marked processed before its side effects
// complete and then the handler crashes, a marked-but-never-finished event
// would be silently skipped on redelivery. Checking first and marking last
// avoids that: a crash mid-cascade simply leaves the event unmarked, so
// redelivery reruns the (idempotent) cascade to completion.
//
// The underlying table's retention window (8 days) is enforced by a
// separate, periodic CleanupExpired call (see
// postgres.ProcessedEventsRepository), not a parameter here — this port
// only covers the per-event read/write path a consumer needs.
type IdempotencyStore interface {
	// IsProcessed reports whether eventID has already been recorded as
	// successfully processed.
	IsProcessed(ctx context.Context, eventID uuid.UUID) (bool, error)

	// MarkProcessed records eventID as successfully processed. Safe to
	// call more than once for the same eventID.
	MarkProcessed(ctx context.Context, eventID uuid.UUID) error
}
