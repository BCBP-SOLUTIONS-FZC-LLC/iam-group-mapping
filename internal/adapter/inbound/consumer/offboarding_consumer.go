// Package consumer implements the inbound adapter for this service's ONLY
// event-driven behavior: consuming TenantOffboarded from
// tenant-lifecycle-groupmap-q and cascading the deletion of every mapping
// owned by that tenant. This service publishes zero events — there is no
// outbox, no SNS producer, and no glue registration anywhere in this
// codebase.
package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
	events "github.com/bcbp/platform-events"
)

// Metrics for the offboarding cascade itself
// (group_mapping_tenant_offboarding_cascade_total) are recorded by
// internal/core/service.OffboardingService, not here — this adapter only
// unmarshals, dedups, and delegates.

// ProcessedEventRetention is how long a processed_events row is kept
// before it becomes eligible for cleanup (see LLD EVENTS section: 8 days),
// matching the SQS DLQ's own message retention so a dedup record never
// expires while a redelivery could still plausibly arrive.
const ProcessedEventRetention = 8 * 24 * time.Hour

const tenantOffboardedEventType = "TenantOffboarded"

// tenantOffboardedPayload is the wire format of a TenantOffboarded event
// delivered on tenant-lifecycle-groupmap-q (see api/asyncapi.yaml).
type tenantOffboardedPayload struct {
	EventID    uuid.UUID `json:"event_id"`
	EventType  string    `json:"event_type"`
	TenantID   uuid.UUID `json:"tenant_id"`
	OccurredAt time.Time `json:"occurred_at"`
}

// OffboardingConsumer implements events.Handler for
// tenant-lifecycle-groupmap-q.
type OffboardingConsumer struct {
	service     port.TenantOffboardingService
	idempotency port.IdempotencyStore
	logger      *slog.Logger
	tracer      trace.Tracer
}

var _ events.Handler = (*OffboardingConsumer)(nil)

// NewOffboardingConsumer builds an OffboardingConsumer.
func NewOffboardingConsumer(
	service port.TenantOffboardingService,
	idempotency port.IdempotencyStore,
	logger *slog.Logger,
	tracer trace.Tracer,
) *OffboardingConsumer {
	return &OffboardingConsumer{
		service:     service,
		idempotency: idempotency,
		logger:      logger,
		tracer:      tracer,
	}
}

// Handle implements events.Handler.
//
// Idempotency is checked before doing any work and recorded only after the
// cascade fully succeeds (see port.IdempotencyStore's doc comment for why
// that ordering matters). Returning a non-nil error leaves the message on
// the queue for redelivery by platform-events' Consumer; since the cascade
// is itself idempotent, redelivery after a partial failure is always safe.
func (c *OffboardingConsumer) Handle(ctx context.Context, msg events.Message) error {
	ctx, span := c.tracer.Start(ctx, "OffboardingConsumer.Handle")
	defer span.End()

	var payload tenantOffboardedPayload
	if err := json.Unmarshal([]byte(msg.Body), &payload); err != nil {
		return fmt.Errorf("offboardingconsumer: unmarshal message %s: %w", msg.MessageID, err)
	}
	if payload.EventType != "" && payload.EventType != tenantOffboardedEventType {
		c.logger.WarnContext(ctx, "ignoring unexpected event type on tenant-lifecycle-groupmap-q",
			slog.String("event_type", payload.EventType),
			slog.String("message_id", msg.MessageID),
		)
		return nil
	}
	if payload.EventID == uuid.Nil || payload.TenantID == uuid.Nil {
		return fmt.Errorf("offboardingconsumer: message %s missing event_id or tenant_id", msg.MessageID)
	}

	logger := c.logger.With(
		slog.String(observability.LogFieldTenantID, payload.TenantID.String()),
		slog.String("event_id", payload.EventID.String()),
		slog.Int("receive_count", msg.ReceiveCount),
	)

	processed, err := c.idempotency.IsProcessed(ctx, payload.EventID)
	if err != nil {
		return fmt.Errorf("offboardingconsumer: check idempotency for event %s: %w", payload.EventID, err)
	}
	if processed {
		logger.InfoContext(ctx, "duplicate TenantOffboarded delivery, skipping cascade")
		return nil
	}

	if err := c.service.HandleTenantOffboarded(ctx, payload.TenantID); err != nil {
		return fmt.Errorf("offboardingconsumer: handle tenant offboarded for tenant %s: %w", payload.TenantID, err)
	}

	if err := c.idempotency.MarkProcessed(ctx, payload.EventID, tenantOffboardedEventType, ProcessedEventRetention); err != nil {
		return fmt.Errorf("offboardingconsumer: mark event %s processed: %w", payload.EventID, err)
	}

	logger.InfoContext(ctx, "TenantOffboarded cascade complete")
	return nil
}
