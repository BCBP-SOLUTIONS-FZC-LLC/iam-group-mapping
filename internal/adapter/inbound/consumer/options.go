package consumer

import (
	"context"
	"encoding/json"
	"errors"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// dlqObserveReceiveCount is the ApproximateReceiveCount above which
// platform-events hands a delivery to DeadLetterHandler instead of Handle —
// one short of the queue's RedrivePolicy maxReceiveCount=5.
const dlqObserveReceiveCount = 4

// Options is the option set tenant-lifecycle-groupmap-q's consumer
// is built with. Lives here, not in cmd/group-mapping, so both unit tests and
// test/integration exercise the exact options run() uses.
func Options(concurrency int, logger port.Logger) []events.ConsumerOption {
	return []events.ConsumerOption{
		events.WithConcurrency(concurrency),
		// WithMaxReceiveCount is one short of tenant-lifecycle-groupmap-q's
		// own RedrivePolicy maxReceiveCount=5 (api/asyncapi.yaml):
		// platform-events routes a delivery to the dead-letter handler only
		// when ApproximateReceiveCount EXCEEDS this value, and SQS never
		// makes a 6th delivery — it redrives after the 5th. At 5 (the
		// previous value) DeadLetterHandler therefore never fired, proven by
		// test/integration/consumer_floci_test.go. At 4 the handler sees
		// deliveries 1-4 and DeadLetterHandler observes the 5th, just before
		// SQS moves the message. Deliberately observability-only: it always
		// returns a non-nil error, so platform-events never deletes the
		// message itself — the actual DLQ move stays entirely SQS's own
		// redrive policy's job. WithVisibilityTimeout is deliberately not
		// set here, matching every sibling service's own consumer — the SQS
		// queue's own configured VisibilityTimeout remains the source of
		// truth.
		events.WithMaxReceiveCount(dlqObserveReceiveCount),
		events.WithDeadLetterHandler(DeadLetterHandler(logger)),
		// WithConsumerCodec strips the Glue header iam-org-membership adds
		// when its registry is configured — without it, platform-events
		// fails to decode every such TenantMembershipsPurged before Handle
		// ever runs (events.GlueDecodeCodec, platform-events).
		events.WithConsumerCodec(events.GlueDecodeCodec{}),
	}
}

// DeadLetterHandler returns an events.Handler invoked when a message's
// ApproximateReceiveCount exceeds dlqObserveReceiveCount — i.e. on the 5th
// and last delivery of a poison message SQS's own redrive policy is about
// to move to the DLQ. This
// handler is deliberately observability-only: it always returns a non-nil
// error, so platform-events never deletes the message itself on our
// behalf, leaving the actual DLQ move entirely to SQS's redrive policy.
// Its only job is to emit one clearly-labeled, immediately-actionable log
// line — with the tenant id that's about to fail cascade-delete — before
// the CloudWatch DLQ-depth alert (deploy/monitoring/app-alerts.yml) would
// otherwise be the first signal an operator sees.
func DeadLetterHandler(logger port.Logger) events.Handler {
	return func(_ context.Context, env events.Envelope[json.RawMessage]) error {
		logger.Error("tenant-lifecycle-groupmap-q: message exhausted retries, SQS will move it to the DLQ", map[string]any{
			"event_id":                     env.ID,
			"event_type":                   env.Type,
			observability.LogFieldTenantID: env.TenantID,
		})
		return errors.New("deadLetterHandler: observability-only, leaving DLQ routing to SQS's own redrive policy")
	}
}
