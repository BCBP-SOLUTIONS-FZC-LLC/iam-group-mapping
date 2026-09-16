package consumer

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/port"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/observability"
	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"
)

const catalogConsumerName = "catalog_consumer"
const departmentCatalogChangedEventType = "DepartmentCatalogChanged"

// CatalogConsumer implements a platform-events Handler for
// catalog-groupmap-q. On receipt of a DepartmentCatalogChanged event it
// immediately evicts gm:departments and the stale-if-error fallback
// (gm:departments:stale), collapsing the worst-case cache propagation delay
// from ~11 minutes (primary TTL) to <1 second.
//
// Important differences from OffboardingConsumer:
//   - Do NOT call stripGlueHeader() — catalog-admin publishes plain
//     CloudEvents 1.0 JSON with no Glue wire-format header.
//   - env.TenantID is intentionally empty — DepartmentCatalogChanged is a
//     global (non-tenant-scoped) event; only env.ID and env.Type are used.
type CatalogConsumer struct {
	cache       port.Cache
	idempotency port.IdempotencyStore
	metrics     *observability.Metrics
	logger      port.SlogStyleLogger
	tracer      trace.Tracer
}

// NewCatalogConsumer builds a CatalogConsumer. logger is the shared
// gincommon-backed Logger built once in main(). metrics may be nil in
// tests; production always passes the process-wide collectors.
func NewCatalogConsumer(
	cache port.Cache,
	idempotency port.IdempotencyStore,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer trace.Tracer,
) *CatalogConsumer {
	return &CatalogConsumer{
		cache:       cache,
		idempotency: idempotency,
		metrics:     metrics,
		logger:      port.NewSlogStyleLogger(logger),
		tracer:      tracer,
	}
}

// Handle implements events.Handler.
//
// The cache invalidation is idempotent — clearing gm:departments twice is
// always safe. Idempotency tracking via processed_events prevents redundant
// invalidations under SQS at-least-once redelivery but is not strictly
// required for correctness.
func (c *CatalogConsumer) Handle(ctx context.Context, env events.Envelope[json.RawMessage]) error {
	ctx, span := c.tracer.Start(ctx, "CatalogConsumer.Handle")
	defer span.End()

	if env.Type != "" && env.Type != departmentCatalogChangedEventType {
		return ackUnknown(ctx, c.idempotency, c.metrics, c.logger, catalogConsumerName, env)
	}

	// DepartmentCatalogChanged is plain CloudEvents 1.0 JSON — do NOT call
	// stripGlueHeader(); catalog-admin publishes no Glue wire-format header.

	eventID, err := uuid.Parse(env.ID)
	if err != nil || eventID == uuid.Nil {
		return fmt.Errorf("catalogconsumer: envelope has invalid or missing id %q", env.ID)
	}

	processed, err := skipDuplicate(ctx, c.idempotency, c.metrics, catalogConsumerName, eventID)
	if err != nil {
		return fmt.Errorf("catalogconsumer: check idempotency for event %s: %w", eventID, err)
	}
	if processed {
		c.logger.InfoContext(ctx, "duplicate DepartmentCatalogChanged delivery, skipping cache invalidation",
			"event_id", eventID.String())
		return nil
	}

	if err := c.cache.InvalidateDepartments(ctx); err != nil {
		return fmt.Errorf("catalogconsumer: invalidate departments cache for event %s: %w", eventID, err)
	}

	if err := c.idempotency.MarkProcessed(ctx, eventID); err != nil {
		return fmt.Errorf("catalogconsumer: mark event %s processed: %w", eventID, err)
	}

	c.logger.InfoContext(ctx, "DepartmentCatalogChanged processed — gm:departments cache cleared",
		"event_id", eventID.String())
	return nil
}
