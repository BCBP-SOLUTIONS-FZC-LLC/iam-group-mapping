package consumer

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"
)

const processedEventsConsumer = "offboarding_consumer"

// skipDuplicate is the cheap processed_events probe every known-type
// handler runs before doing work. A hit increments
// group_mapping_processed_events_duplicates_total and short-circuits —
// matching iam-realm-provisioner's skipDuplicate. platform-events has no
// processed-events API; Envelope.ID + INSERT ON CONFLICT DO NOTHING is
// the library's documented consumer pattern.
func skipDuplicate(ctx context.Context, store port.IdempotencyStore, metrics *observability.Metrics, eventID uuid.UUID) (bool, error) {
	processed, err := store.IsProcessed(ctx, eventID)
	if err != nil {
		return false, err
	}
	if processed {
		if metrics != nil {
			metrics.RecordProcessedEventsDuplicate(processedEventsConsumer)
		}
		return true, nil
	}
	return false, nil
}

// ackUnknown is the org-membership / realm-provisioner forward-compat
// path: an event type with no wired handler is logged, counted, and
// recorded in processed_events so redelivery does not storm the same
// unknown type.
func ackUnknown(ctx context.Context, store port.IdempotencyStore, metrics *observability.Metrics, log port.SlogStyleLogger, env events.Envelope[json.RawMessage]) error {
	eventID, err := uuid.Parse(env.ID)
	if err != nil || eventID == uuid.Nil {
		return fmt.Errorf("offboardingconsumer: unknown type %q with invalid id %q", env.Type, env.ID)
	}
	if metrics != nil {
		metrics.RecordUnknownEventAcknowledged(processedEventsConsumer, env.Type)
	}
	log.InfoContext(ctx, "unknown event type — silently acknowledging",
		"event_type", env.Type, "event_id", env.ID, "consumer", processedEventsConsumer)
	if err := store.MarkProcessed(ctx, eventID); err != nil {
		return fmt.Errorf("offboardingconsumer: mark unknown event %s processed: %w", env.ID, err)
	}
	return nil
}
