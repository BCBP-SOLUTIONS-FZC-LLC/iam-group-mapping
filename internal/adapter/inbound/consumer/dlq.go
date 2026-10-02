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

// checkDLQ resolves queueURL's DLQ at startup, as platform-events
// recommends. A missing or malformed RedrivePolicy (ErrDLQNotConfigured /
// ErrDLQInvalidRedrivePolicy) is a deployment error, returned so startup
// fails. Any other failure is transient (IRSA not ready yet, throttling): it
// is logged and routing stays on, because SendToDLQ resolves the DLQ again
// on first use and does not cache a failed lookup.
func checkDLQ(ctx context.Context, dlq events.DLQPublisher, queueURL string, log observability.SlogStyleLogger) error {
	ctx, cancel := context.WithTimeout(ctx, dlqResolveTimeout)
	defer cancel()
	dlqURL, err := dlq.ResolveDLQ(ctx, queueURL)
	switch {
	case err == nil:
		log.InfoContext(ctx, "DLQ routing wired", "queue_url", queueURL, "dlq_url", dlqURL)
		return nil
	case errors.Is(err, events.ErrDLQNotConfigured), errors.Is(err, events.ErrDLQInvalidRedrivePolicy):
		return fmt.Errorf("resolve the DLQ of %s: %w", queueURL, err)
	default:
		log.WarnContext(ctx, "DLQ not resolved at startup — it is resolved again on the first forward",
			"queue_url", queueURL, "error", err.Error())
		return nil
	}
}

// routeRejectsToDLQ forwards a message whose handler returned a permanent
// reject (dlqReason) to queueURL's DLQ, via platform-events' DLQPublisher,
// and acknowledges the source message. platform-events retries every
// handler error, so without this a reject would be redelivered until the
// receive limit, four deliveries later. Any other outcome passes through
// untouched. If the forward fails, the original error is returned and the
// message falls back to normal retry and redrive.
func (c *OffboardingConsumer) routeRejectsToDLQ(h events.Handler, dlq events.DLQPublisher, queueURL string) events.Handler {
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		err := h(ctx, env)
		reason, ok := dlqReason(err)
		if !ok {
			return err
		}
		if sErr := c.forward(ctx, dlq, queueURL, env, reason); sErr != nil {
			c.logger.WarnContext(ctx, "DLQ forward failed — falling back to SQS retry and redrive",
				"event_id", env.ID, "event_type", env.Type, observability.LogFieldTenantID, env.TenantID, "reason", reason,
				"retryable", errors.Is(sErr, events.ErrRetryable), "error", sErr.Error())
			return err
		}
		c.metrics.RecordMessageDeadLettered(QueueName, env.Type, reason)
		c.logger.WarnContext(ctx, "permanent reject forwarded to the DLQ",
			"event_id", env.ID, "event_type", env.Type, observability.LogFieldTenantID, env.TenantID, "reason", reason, "error", err.Error())
		return nil
	}
}

// forward sends the ORIGINAL SQS message — raw body (still Glue-framed when
// the producer used its codec) and message attributes such as traceparent —
// as platform-events recommends, so a redrive replays exactly what arrived.
// Only when the original is unavailable (the handler ran outside the SQS
// consumer) or the DLQ refuses it as an invalid message (for example more
// attributes than SQS allows beside the reserved ones) does it fall back to
// the decoded envelope (dlqBody).
func (c *OffboardingConsumer) forward(ctx context.Context, dlq events.DLQPublisher, queueURL string, env events.Envelope[json.RawMessage], reason string) error {
	if src, ok := events.SourceMessageFromContext(ctx); ok && len(src.Body) > 0 {
		err := dlq.SendToDLQ(ctx, queueURL, src.Body, src.Attributes, reason)
		if !errors.Is(err, events.ErrDLQInvalidMessage) {
			return err
		}
		c.logger.WarnContext(ctx, "DLQ refused the original message — forwarding the decoded envelope instead",
			"event_id", env.ID, "error", err.Error())
	}
	body, err := dlqBody(env)
	if err != nil {
		return err
	}
	return dlq.SendToDLQ(ctx, queueURL, body, map[string]string{events.DLQAttrEventType: env.Type}, reason)
}

// dlqBody is the decoded envelope as it goes to the DLQ when the original
// message is unavailable. dataschema is cleared because Payload is already
// Glue-decoded, so a redrive back to the source queue is not decoded twice.
// A Payload that is not valid JSON (a schema violation) cannot be marshaled
// as raw JSON, so it travels as a JSON string holding its bytes.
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
