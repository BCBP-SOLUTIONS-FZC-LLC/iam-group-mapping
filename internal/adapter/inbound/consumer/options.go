package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// dlqObserveReceiveCount is the ApproximateReceiveCount above which
// platform-events hands a delivery to DeadLetterHandler instead of Handle —
// one short of the queue's RedrivePolicy maxReceiveCount=5.
const dlqObserveReceiveCount = 4

// Settings is what Options builds tenant-lifecycle-groupmap-q's consumer
// from. A zero duration leaves that option at the library default.
type Settings struct {
	Concurrency int
	// VisibilityTimeout is the queue's own VisibilityTimeout (60s in
	// deploy/iam/policy.tf.example). Setting it makes platform-events
	// extend visibility while a message is still being processed, so a slow
	// cascade is not redelivered mid-run, and bounds each DLQ forward to
	// half of it.
	VisibilityTimeout time.Duration
	// HandlerTimeout bounds one message's processing (decode, dead-letter
	// handler and handler). A hung cascade is then canceled and redelivered
	// instead of holding the message invisible forever.
	HandlerTimeout time.Duration
	// DrainTimeout is how long Stop waits for in-flight messages.
	DrainTimeout time.Duration
	// QueueDepthInterval enables events.WithQueueDepthMetrics: platform-events
	// samples the queue's and its RedrivePolicy DLQ's backlog into
	// platform_queue_depth / platform_dlq_depth at this interval (minimum
	// 10s). Both gauges are registry-proposed, so they are graphed, not
	// alerted on; the backlog alerts stay on CloudWatch until ratification.
	QueueDepthInterval time.Duration
	// DLQ enables events.WithDLQForwarding: a body that is not a valid
	// envelope, and the last delivery of a message that kept failing, are
	// forwarded (raw body and attributes) to the queue's RedrivePolicy DLQ
	// and deleted only once the forward succeeds. Without it (nil — tests)
	// a malformed body is deleted and lost, and the last delivery is left
	// for SQS's own redrive.
	DLQ events.DLQPublisher
}

// Options is the option set tenant-lifecycle-groupmap-q's consumer
// is built with. Lives here, not in cmd/group-mapping, so both unit tests and
// test/integration exercise the exact options run() uses.
// metrics may be nil (tests); DeadLetterHandler then only logs.
func Options(s Settings, logger port.Logger, metrics *observability.Metrics) []events.ConsumerOption {
	opts := []events.ConsumerOption{
		events.WithConcurrency(s.Concurrency),
		// WithMaxReceiveCount is one short of tenant-lifecycle-groupmap-q's
		// own RedrivePolicy maxReceiveCount=5 (api/asyncapi.yaml):
		// platform-events routes a delivery to the dead-letter handler only
		// when ApproximateReceiveCount EXCEEDS this value, and SQS never
		// makes a 6th delivery — it redrives after the 5th. At 4 the handler
		// sees deliveries 1-4 and DeadLetterHandler the 5th. With DLQ
		// forwarding, platform-events then forwards that 5th delivery
		// itself; permanent rejects don't wait for it at all (Pipeline
		// forwards them on their first delivery, dlq.go).
		events.WithMaxReceiveCount(dlqObserveReceiveCount),
		events.WithDeadLetterHandler(DeadLetterHandler(logger, metrics, s.DLQ != nil)),
		// WithConsumerCodec strips the Glue header iam-org-membership adds
		// when its registry is configured — without it, platform-events
		// fails to decode every such TenantMembershipsPurged before Handle
		// ever runs (events.GlueDecodeCodec, platform-events).
		events.WithConsumerCodec(events.GlueDecodeCodec{}),
	}
	if s.DLQ != nil {
		opts = append(opts, events.WithDLQForwarding(s.DLQ))
	}
	if s.VisibilityTimeout > 0 {
		opts = append(opts, events.WithVisibilityTimeout(s.VisibilityTimeout))
	}
	if s.HandlerTimeout > 0 {
		opts = append(opts, events.WithHandlerTimeout(s.HandlerTimeout))
	}
	if s.DrainTimeout > 0 {
		opts = append(opts, events.WithDrainTimeout(s.DrainTimeout))
	}
	if s.QueueDepthInterval > 0 {
		opts = append(opts, events.WithQueueDepthMetrics(s.QueueDepthInterval))
	}
	return opts
}

// DeadLetterHandler returns an events.Handler invoked when a message's
// ApproximateReceiveCount exceeds dlqObserveReceiveCount — the 5th and last
// delivery of a message that kept failing. It logs one actionable line (with
// the tenant whose purge did not apply) and counts the message in
// iam_group_mapping_dead_lettered_messages_total{reason="retries_exhausted"}.
//
// With DLQ forwarding (forwarding true) it returns nil, so platform-events
// forwards the original message to the DLQ (platform_dlq_messages_total{
// reason="max_receive_count"}) and deletes it only once that succeeds.
// Without forwarding it must return an error: nil would delete the message
// outright, so the error leaves it for SQS's own redrive. If the forward
// that follows fails, the message stays on the queue and SQS's redrive
// (maxReceiveCount=5) moves it to the same DLQ; platform-events counts that
// as platform_messages_failed_total{reason="dead_letter_error"}, which
// GroupMappingDLQForwardFailing alerts on.
func DeadLetterHandler(logger port.Logger, metrics *observability.Metrics, forwarding bool) events.Handler {
	log := observability.NewSlogStyleLogger(logger)
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		metrics.RecordMessageDeadLettered(QueueName, env.Type, observability.DLQReasonRetriesExhausted)
		// ErrorContext attaches the delivery's trace_id.
		log.ErrorContext(ctx, "tenant-lifecycle-groupmap-q: message exhausted retries, moving it to the DLQ",
			"event_id", env.ID, "event_type", env.Type, observability.LogFieldTenantID, env.TenantID)
		if forwarding {
			return nil
		}
		return errors.New("deadLetterHandler: no DLQ forwarding configured, leaving the message for SQS's own redrive")
	}
}
