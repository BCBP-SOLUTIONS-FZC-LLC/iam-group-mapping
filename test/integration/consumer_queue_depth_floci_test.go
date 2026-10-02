//go:build integration

package integration

import (
	"context"
	"path"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"

	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
)

// gaugeValue returns the value of name{queue=queue} in reg, and whether the
// series exists.
func gaugeValue(t *testing.T, reg *prometheus.Registry, name, queue string) (float64, bool) {
	t.Helper()
	mfs, err := reg.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "queue" && l.GetValue() == queue {
					return m.GetGauge().GetValue(), true
				}
			}
		}
	}
	return 0, false
}

// With Settings.QueueDepthInterval (SQS_QUEUE_DEPTH_INTERVAL), platform-events
// samples the source queue's backlog and that of the DLQ its RedrivePolicy
// names into platform_queue_depth / platform_dlq_depth, both labeled with
// the SOURCE queue's name, against real SQS (floci).
func TestConsumer_QueueDepthMetrics(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping floci integration test in short mode")
	}
	endpoint := startFloci(t)
	queueURL, dlqURL := newQueueWithDLQ(t, endpoint)
	for range 3 {
		sqsCall(t, endpoint, "SendMessage", map[string]any{"QueueUrl": dlqURL, "MessageBody": "parked"})
	}

	// The sampler records only into platform-events' own collectors, which
	// exist once InitMetrics has run (main.go's initMetrics does this before
	// the consumer starts).
	reg := prometheus.NewRegistry()
	_, err := events.InitMetrics(events.MetricsIdentity{Domain: "iam", Service: "group-mapping", Environment: "test"}, reg,
		events.WithEventTypes(consumeradapter.ConsumedEventTypes...))
	require.NoError(t, err)

	c := consumeradapter.NewOffboardingConsumer(&countingCascade{}, nil, &errLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	cons, err := events.NewSQSConsumer(
		events.SQSConfig{QueueURL: queueURL, Region: "ap-south-1", EndpointURL: endpoint, MaxMessages: 1, WaitSeconds: 1},
		pipeline(t, c, consumeradapter.PipelineConfig{Ledger: &memLedger{}}),
		consumeradapter.Options(consumeradapter.Settings{Concurrency: 1, VisibilityTimeout: 2 * time.Second, QueueDepthInterval: 10 * time.Second}, &errLogger{}, nil)...,
	)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = cons.Start(ctx) }()
	t.Cleanup(func() { cancel(); _ = cons.Stop() })

	queue := path.Base(queueURL)
	require.Eventually(t, func() bool {
		v, ok := gaugeValue(t, reg, "platform_dlq_depth", queue)
		return ok && v == 3
	}, 30*time.Second, 200*time.Millisecond, "platform_dlq_depth{queue=%q} never reported the DLQ's 3 messages", queue)
	v, ok := gaugeValue(t, reg, "platform_queue_depth", queue)
	require.True(t, ok, "platform_queue_depth{queue=%q} missing", queue)
	require.Zero(t, v, "the source queue is empty")
}
