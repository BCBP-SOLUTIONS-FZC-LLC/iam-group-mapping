package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/inbox"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// ErrSchemaViolation marks a consumed payload that fails its embedded JSON
// Schema. It is permanent — the same bytes fail on every redelivery — so the
// DLQ router forwards it at once (DLQReason=schema_violation).
var ErrSchemaViolation = errors.New("consumed event payload violates its embedded schema")

// PayloadValidator is satisfied by *SchemaValidator.
type PayloadValidator interface {
	Validate(eventType string, payload []byte) error
}

// PipelineConfig is what Pipeline wires around Handle. Only Ledger is
// required: a nil Validator skips schema validation, and a nil DLQ skips DLQ
// routing (tests).
type PipelineConfig struct {
	Ledger    inbox.Ledger
	Validator PayloadValidator
	DLQ       events.DLQPublisher
	QueueURL  string
}

// Pipeline builds tenant-lifecycle-groupmap-q's handler, outermost first:
//
//  1. DLQ routing — a permanent reject (dlqReason) is forwarded to the DLQ
//     and acknowledged (routeRejectsToDLQ);
//  2. envelope and consumed-schema checks (rejectMalformed, validateConsumed);
//  3. platform-events' inbox dedup (WithDedup);
//  4. Handle.
//
// The Tier 1 message metrics (platform_messages_received/processed/
// failed_total, platform_retry_total, platform_dlq_messages_total) are
// platform-events' own, recorded by its SQS consumer around this handler: a
// forwarded reject counts there as platform_dlq_messages_total{reason=
// "explicit"}, and this service's reason in
// iam_group_mapping_dead_lettered_messages_total.
//
// ctx is used once, for the startup RedrivePolicy lookup (checkDLQ). A
// missing or malformed RedrivePolicy is returned as an error so startup
// fails; a transient lookup failure leaves routing on.
func (c *OffboardingConsumer) Pipeline(ctx context.Context, cfg PipelineConfig) (events.Handler, error) {
	h := c.WithDedup(cfg.Ledger)
	if cfg.Validator != nil {
		h = c.validateConsumed(h, cfg.Validator)
	}
	h = rejectMalformed(h)
	if cfg.DLQ != nil {
		if err := checkDLQ(ctx, cfg.DLQ, cfg.QueueURL, c.logger); err != nil {
			return nil, err
		}
		h = c.routeRejectsToDLQ(h, cfg.DLQ, cfg.QueueURL)
	}
	return h, nil
}

// rejectMalformed refuses an envelope with no type or a non-UUID id before
// the inbox sees it. The inbox rejects a bad id too, but with an error that
// cannot be told apart from a transient one, so it would be retried until
// SQS's redrive instead of being forwarded as a permanent reject.
func rejectMalformed(h events.Handler) events.Handler {
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		if env.Type == "" {
			return fmt.Errorf("offboardingconsumer: envelope %q has no type: %w", env.ID, ErrMalformedEnvelope)
		}
		if id, err := uuid.Parse(env.ID); err != nil || id == uuid.Nil {
			return fmt.Errorf("offboardingconsumer: envelope has invalid or missing id %q: %w", env.ID, ErrMalformedEnvelope)
		}
		return h(ctx, env)
	}
}

// validateConsumed checks each envelope's (already Glue-decoded) payload
// against the embedded schema for env.Type before h runs. This is the
// consumer's own contract (api/asyncapi.yaml), not the producer's Glue
// schema, so it needs no Glue call. A type with no embedded schema passes
// through untouched, so Handle's acknowledge-unknown path still sees it. A
// violation is logged and returned as ErrSchemaViolation, which the DLQ
// router forwards (iam_group_mapping_dead_lettered_messages_total{reason=
// "schema_violation"}).
// Errors from h are returned unchanged.
func (c *OffboardingConsumer) validateConsumed(h events.Handler, v PayloadValidator) events.Handler {
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		err := v.Validate(env.Type, env.Payload)
		if err == nil || errors.Is(err, ErrNoSchema) {
			return h(ctx, env)
		}
		c.logger.WarnContext(ctx, "consumed event violates its embedded schema — rejecting to the DLQ",
			"event_id", env.ID, "event_type", env.Type, observability.LogFieldTenantID, env.TenantID, "source", env.Source, "error", err.Error())
		return fmt.Errorf("%w: %w", ErrSchemaViolation, err)
	}
}
