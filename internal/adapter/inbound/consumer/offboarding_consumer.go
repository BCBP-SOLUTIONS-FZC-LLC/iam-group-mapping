// Package consumer implements the inbound adapters for this service's two
// event-driven behaviors:
//   - OffboardingConsumer: consumes TenantMembershipsPurged from
//     tenant-lifecycle-groupmap-q and cascades deletion of a tenant's mappings.
//   - CatalogConsumer: consumes DepartmentCatalogChanged from catalog-groupmap-q
//     and immediately clears gm:departments so GM-4 validation reflects catalog
//     writes in <1 second rather than waiting for the TTL.
//
// This service publishes zero events — there is no outbox, no SNS producer,
// and no glue registration anywhere in this codebase.
//
// TenantMembershipsPurged is iam-org-membership's tenant-scoped cascade
// signal on iam.membership.events (renamed from TenantOffboarded so it no
// longer collides with Realm Provisioner's own, differently-scoped
// TenantOffboarded event, which Core only consumes, never re-emits). This
// consumer was originally built against the pre-rename name — updated here
// to match Core's current contract.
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

// Metrics for the offboarding cascade itself
// (group_mapping_tenant_offboarding_cascade_total) are recorded by
// internal/core/service.OffboardingService, not here — this adapter only
// dedups and delegates.
//
// processed_events' 8-day retention (LLD EVENTS section, matching the SQS
// DLQ's own message retention so a dedup record never expires while a
// redelivery could still plausibly arrive) is enforced by a periodic
// batched-delete sweep against processed_at, not a per-row expiry — see
// the processedEventRetention constant and CleanupExpired call in
// cmd/group-mapping/main.go, not here at MarkProcessed time.

const offboardingConsumerName = "offboarding_consumer"
const tenantMembershipsPurgedEventType = "TenantMembershipsPurged"

// glueHeaderSize is the fixed length of the AWS Glue Schema Registry
// wire-format header prepended to every SNS message when the producer
// (iam-org-membership) has GLUE_REGISTRY_NAME set:
//   - byte 0:    0x03 — header version
//   - byte 1:    0x00 — no compression
//   - bytes 2–17: 16-byte schema-version UUID (big-endian)
//
// Gap-15 fix: strip this header before JSON decoding so this consumer
// works whether or not the upstream producer has Glue encoding enabled.
const glueHeaderSize = 18

// stripGlueHeader removes the 18-byte Glue wire-format header when present.
// Returns the original slice unchanged if the payload does not start with
// the 0x03 magic byte — safe to call unconditionally on every message.
func stripGlueHeader(data json.RawMessage) json.RawMessage {
	if len(data) > glueHeaderSize && data[0] == 0x03 {
		return data[glueHeaderSize:]
	}
	return data
}

// OffboardingConsumer implements a platform-events Handler for
// tenant-lifecycle-groupmap-q. The envelope's own ID/Type/TenantID fields
// (the canonical platform-events wire format — see api/asyncapi.yaml) carry
// everything this cascade needs; TenantMembershipsPurged's payload
// (tenant_id, actor_id) has no additional fields this cascade needs beyond
// the envelope's own TenantID (mirrors iam-org-membership's
// MembershipEventConsumer handling of the same event type).
type OffboardingConsumer struct {
	service     port.TenantOffboardingService
	idempotency port.IdempotencyStore
	metrics     *observability.Metrics
	logger      port.SlogStyleLogger
	tracer      trace.Tracer
}

// NewOffboardingConsumer builds an OffboardingConsumer. logger is the
// shared gincommon-backed Logger built once in main() — see
// service.NewGroupMappingService's doc comment. metrics may be nil in
// tests; production always passes the process-wide collectors.
func NewOffboardingConsumer(
	service port.TenantOffboardingService,
	idempotency port.IdempotencyStore,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer trace.Tracer,
) *OffboardingConsumer {
	return &OffboardingConsumer{
		service:     service,
		idempotency: idempotency,
		metrics:     metrics,
		logger:      port.NewSlogStyleLogger(logger),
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
func (c *OffboardingConsumer) Handle(ctx context.Context, env events.Envelope[json.RawMessage]) error {
	ctx, span := c.tracer.Start(ctx, "OffboardingConsumer.Handle")
	defer span.End()

	if env.Type != "" && env.Type != tenantMembershipsPurgedEventType {
		return ackUnknown(ctx, c.idempotency, c.metrics, c.logger, offboardingConsumerName, env)
	}

	// Gap-15 fix: strip Glue wire-format header if present so this consumer
	// works whether iam-org-membership has GLUE_REGISTRY_NAME set or not.
	env.Payload = stripGlueHeader(env.Payload)

	eventID, err := uuid.Parse(env.ID)
	if err != nil || eventID == uuid.Nil {
		return fmt.Errorf("offboardingconsumer: envelope has invalid or missing id %q", env.ID)
	}
	tenantID, err := uuid.Parse(env.TenantID)
	if err != nil || tenantID == uuid.Nil {
		return fmt.Errorf("offboardingconsumer: envelope %s has invalid or missing tenant_id %q", env.ID, env.TenantID)
	}

	processed, err := skipDuplicate(ctx, c.idempotency, c.metrics, offboardingConsumerName, eventID)
	if err != nil {
		return fmt.Errorf("offboardingconsumer: check idempotency for event %s: %w", eventID, err)
	}
	if processed {
		c.logger.InfoContext(ctx, "duplicate TenantMembershipsPurged delivery, skipping cascade",
			observability.LogFieldTenantID, tenantID.String(), "event_id", eventID.String())
		return nil
	}

	if err := c.service.HandleTenantOffboarded(ctx, tenantID); err != nil {
		return fmt.Errorf("offboardingconsumer: handle tenant offboarded for tenant %s: %w", tenantID, err)
	}

	if err := c.idempotency.MarkProcessed(ctx, eventID); err != nil {
		return fmt.Errorf("offboardingconsumer: mark event %s processed: %w", eventID, err)
	}

	c.logger.InfoContext(ctx, "TenantMembershipsPurged cascade complete",
		observability.LogFieldTenantID, tenantID.String(), "event_id", eventID.String())
	return nil
}
