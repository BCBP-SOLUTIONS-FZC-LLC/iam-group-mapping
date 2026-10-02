package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// dlqResolveTimeout bounds the startup RedrivePolicy lookup.
const dlqResolveTimeout = 5 * time.Second

// dlqReason reports whether err is a permanent reject that belongs in the
// DLQ now, rather than after the queue's maxReceiveCount deliveries, and
// under which DLQReason (also the iam_group_mapping_dead_lettered_messages_total
// reason).
func dlqReason(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrSchemaViolation):
		return observability.DLQReasonSchemaViolation, true
	case errors.Is(err, ErrMalformedEnvelope):
		return observability.DLQReasonMalformedEnvelope, true
	case errors.Is(err, ErrPayloadMismatch):
		return observability.DLQReasonPayloadMismatch, true
	case errors.Is(err, ErrStalePurge):
		return observability.DLQReasonStalePurge, true
	default:
		return "", false
	}
}

// resolveDLQ checks at startup that queueURL has a RedrivePolicy
// platform-events can forward to. On failure the caller leaves the handler
// unwrapped: permanent rejects then still reach the DLQ through SQS's own
// redrive, just after the full retry budget.
func resolveDLQ(ctx context.Context, dlq events.DLQPublisher, queueURL string, log observability.SlogStyleLogger) bool {
	ctx, cancel := context.WithTimeout(ctx, dlqResolveTimeout)
	defer cancel()
	dlqURL, err := dlq.ResolveDLQ(ctx, queueURL)
	if err != nil {
		log.WarnContext(ctx, "DLQ routing disabled — permanent rejects fall back to SQS redrive after maxReceiveCount",
			"queue_url", queueURL, "error", err.Error())
		return false
	}
	log.InfoContext(ctx, "DLQ routing wired", "queue_url", queueURL, "dlq_url", dlqURL)
	return true
}

// routeRejectsToDLQ forwards an envelope whose handler returned a permanent
// reject (dlqReason) to queueURL's DLQ, via platform-events' DLQPublisher,
// and acknowledges the source message. platform-events retries every
// handler error, so without this a reject would be redelivered until SQS's
// redrive moved it, four deliveries later. Any other outcome passes through
// untouched. If the forward fails, the original error is returned and the
// message falls back to normal retry and redrive.
func (c *OffboardingConsumer) routeRejectsToDLQ(h events.Handler, dlq events.DLQPublisher, queueURL string) events.Handler {
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		err := h(ctx, env)
		reason, ok := dlqReason(err)
		if !ok {
			return err
		}
		body, mErr := dlqBody(env)
		if mErr != nil {
			return errors.Join(err, mErr)
		}
		if sErr := dlq.SendToDLQ(ctx, queueURL, body, map[string]string{events.DLQAttrEventType: env.Type}, reason); sErr != nil {
			c.logger.WarnContext(ctx, "DLQ forward failed — falling back to SQS retry and redrive",
				"event_id", env.ID, "event_type", env.Type, "reason", reason, "error", sErr.Error())
			return err
		}
		c.metrics.RecordMessageDeadLettered(QueueName, env.Type, reason)
		c.logger.WarnContext(ctx, "permanent reject forwarded to the DLQ",
			"event_id", env.ID, "event_type", env.Type, "reason", reason, "error", err.Error())
		return nil
	}
}

// dlqBody is the envelope as it goes to the DLQ. dataschema is cleared
// because Payload is already Glue-decoded, so a redrive back to the source
// queue is not decoded twice. A Payload that is not valid JSON (a schema
// violation) cannot be marshaled as raw JSON, so it travels as a JSON string
// holding its bytes.
func dlqBody(env events.Envelope[json.RawMessage]) ([]byte, error) {
	env.SchemaID = ""
	if len(env.Payload) > 0 && !json.Valid(env.Payload) {
		quoted, err := json.Marshal(string(env.Payload))
		if err != nil {
			return nil, fmt.Errorf("quote invalid payload for the DLQ: %w", err)
		}
		env.Payload = quoted
	}
	body, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("marshal envelope for the DLQ: %w", err)
	}
	return body, nil
}
