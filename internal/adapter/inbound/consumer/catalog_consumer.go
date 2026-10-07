package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// CatalogConsumerName is this consumer's label in metrics and log fields.
// It would also be used as the inbox consumer name if dedup were ever needed
// (GM-OMA-13: clearing gm:departments twice is idempotent, so dedup is
// unnecessary for this consumer — see GM-OMA-12 fix notes).
const CatalogConsumerName = "catalog_consumer"

// CatalogQueueName is the logical name of the SQS queue this consumer reads.
// It drives the dead-letter metric queue label; the SQS URL itself comes from
// CATALOG_SQS_QUEUE_URL.
const CatalogQueueName = "catalog-groupmap-q"

// eventDepartmentCatalogChanged is the event type emitted by iam-catalog-admin
// whenever a department is created, renamed, activated, or retired.
const eventDepartmentCatalogChanged = "DepartmentCatalogChanged"

// invalidationTimeout bounds each gm:departments cache deletion attempt.
const catalogInvalidationTimeout = 2 * time.Second

// CatalogConsumer handles catalog-groupmap-q messages from iam-catalog-admin.
// Its only job is to delete the gm:departments cache key so the next GM-4
// department-mapping write fetches fresh data from the Catalog Service instead
// of validating from a stale up-to-600s cache entry (GM-OMA-12 fix).
//
// No processed_events dedup: deleting gm:departments twice is idempotent and
// safe by construction, so the DB round-trip is unnecessary overhead for this
// consumer. Unknown event types are silently acknowledged.
type CatalogConsumer struct {
	cache   port.Cache
	metrics *observability.Metrics
	logger  observability.SlogStyleLogger
	tracer  observability.Tracer
}

// NewCatalogConsumer builds a CatalogConsumer. logger is the shared
// gincommon-backed Logger built once in main(); metrics may be nil in tests;
// tracer is gincommon's Tracer (observability.NewTracer — NoopTracer in tests).
func NewCatalogConsumer(cache port.Cache, metrics *observability.Metrics, logger port.Logger, tracer observability.Tracer) *CatalogConsumer {
	return &CatalogConsumer{
		cache:   cache,
		metrics: metrics,
		logger:  observability.NewSlogStyleLogger(logger),
		tracer:  tracer,
	}
}

// Handle implements events.Handler for catalog-groupmap-q.
//
// Processing steps:
//  1. Unknown event type → ack (log + count as unknown).
//  2. Parse event_id as UUID; invalid → hard error (stays on queue for retry).
//  3. Delete gm:departments from Valkey (best-effort; TTL self-heals on failure).
func (c *CatalogConsumer) Handle(ctx context.Context, env events.Envelope[json.RawMessage]) error {
	ctx, span := c.tracer.Start(ctx, "CatalogConsumer.Handle")
	defer span.End()

	if env.Type != eventDepartmentCatalogChanged {
		if c.metrics != nil {
			c.metrics.RecordUnknownEventAcknowledged(CatalogConsumerName, env.Type)
		}
		c.logger.InfoContext(ctx, "catalog consumer: unknown event type — acknowledging",
			"event_type", env.Type, "event_id", env.ID, "consumer", CatalogConsumerName)
		return nil
	}

	eventID, err := uuid.Parse(env.ID)
	if err != nil {
		return fmt.Errorf("catalog consumer: invalid event id %q: %w", env.ID, err)
	}
	if eventID == uuid.Nil {
		return fmt.Errorf("catalog consumer: event id must not be the nil UUID %s: %w", env.ID, ErrMalformedEnvelope)
	}

	// Invalidate gm:departments so the next GM-4 write validates against the
	// updated catalog. Failure is best-effort: the 600s TTL self-heals.
	invalidCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), catalogInvalidationTimeout)
	defer cancel()
	if err := c.cache.InvalidateDepartments(invalidCtx); err != nil {
		c.logger.WarnContext(ctx, "catalog consumer: failed to invalidate gm:departments — will self-heal on TTL expiry",
			"event_id", env.ID, "error", err.Error())
		if c.metrics != nil {
			c.metrics.RecordCatalogInvalidation("error")
		}
	} else {
		c.logger.InfoContext(ctx, "catalog consumer: invalidated gm:departments cache on DepartmentCatalogChanged",
			"event_id", env.ID)
		if c.metrics != nil {
			c.metrics.RecordCatalogInvalidation("success")
		}
	}

	return nil
}

// catalogDLQObserveReceiveCount is the ApproximateReceiveCount above which
// platform-events hands a delivery to the catalog dead-letter handler.
// catalog-groupmap-q's own RedrivePolicy maxReceiveCount=5 (asyncapi.yaml)
// redrives after the 5th delivery; at 4 the handler sees deliveries 1-4
// and the dead-letter handler fires exactly once on delivery 5 — one short
// of SQS's own redrive, matching the offboarding consumer's pattern.
// Using 3 would fire the DLH on deliveries 4 AND 5 (double-count), because
// the error return from a handler-without-DLQ-forwarding does not delete
// the message, so SQS redelivers it.
const catalogDLQObserveReceiveCount = 4

// catalogHandlerTimeout bounds one DepartmentCatalogChanged handler call
// (Glue decode + 2s Valkey DEL + scheduling jitter).
const catalogHandlerTimeout = 10 * time.Second

// catalogDrainTimeout bounds Stop()'s wait for in-flight catalog handler
// calls. The handler completes in ≤catalogHandlerTimeout (10s) plus
// scheduling jitter; 12s is enough and keeps the total shutdown sequence
// within the chart's terminationGracePeriodSeconds budget.
const catalogDrainTimeout = 12 * time.Second

// CatalogOptions returns the consumer option set for catalog-groupmap-q.
// visibilityTimeout must equal the queue's own VisibilityTimeout so
// platform-events can extend message visibility while the handler runs;
// without it a message becomes re-visible to other pods before the handler
// finishes. logger and metrics back the dead-letter handler.
func CatalogOptions(visibilityTimeout time.Duration, logger port.Logger, metrics *observability.Metrics) []events.ConsumerOption {
	return []events.ConsumerOption{
		events.WithConcurrency(1),
		events.WithMaxReceiveCount(catalogDLQObserveReceiveCount),
		events.WithDeadLetterHandler(catalogDeadLetterHandler(logger, metrics)),
		events.WithConsumerCodec(events.GlueDecodeCodec{}),
		events.WithVisibilityTimeout(visibilityTimeout),
		events.WithHandlerTimeout(catalogHandlerTimeout),
		events.WithDrainTimeout(catalogDrainTimeout),
	}
}

// catalogDeadLetterHandler is called on the 4th delivery of a
// DepartmentCatalogChanged message that keeps failing. It logs the event,
// counts it in dead_lettered_messages_total, and returns an error so
// platform-events leaves the message for SQS's own redrive (catalog-groupmap-q
// has no DLQPublisher wired — a redrive to catalog-groupmap-q-dlq is the
// backstop).
func catalogDeadLetterHandler(logger port.Logger, metrics *observability.Metrics) events.Handler {
	log := observability.NewSlogStyleLogger(logger)
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		if metrics != nil {
			metrics.RecordMessageDeadLettered(CatalogQueueName, env.Type, observability.DLQReasonRetriesExhausted)
		}
		log.ErrorContext(ctx, "catalog-groupmap-q: message exhausted retries, leaving for SQS redrive",
			"event_id", env.ID, "event_type", env.Type)
		// Return an error: with no DLQPublisher, returning nil would delete
		// the message outright. An error leaves it for SQS's own redrive.
		return errors.New("catalogDeadLetterHandler: no DLQ forwarding, leaving for SQS redrive")
	}
}
