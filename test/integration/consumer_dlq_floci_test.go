//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// These tests run the production consumer pipeline (Pipeline with the real
// embedded schemas and platform-events' SQS DLQPublisher) against a floci
// queue + DLQ configured like production.

// memLedger is an in-memory inbox.Ledger.
type memLedger struct {
	mu   sync.Mutex
	seen map[uuid.UUID]bool
}

func (l *memLedger) IsProcessed(_ context.Context, id uuid.UUID) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[id], nil
}

func (l *memLedger) MarkProcessed(_ context.Context, id uuid.UUID) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[uuid.UUID]bool{}
	}
	l.seen[id] = true
	return nil
}

func (l *memLedger) Consumer() string { return consumeradapter.ConsumerName }

// countingCascade records how many cascades ran.
type countingCascade struct{ calls atomic.Int32 }

func (c *countingCascade) HandleTenantOffboarded(context.Context, uuid.UUID) error {
	c.calls.Add(1)
	return nil
}

// receiveDLQ long-polls url for one message with every attribute.
func receiveDLQ(t *testing.T, endpoint, url string) map[string]any {
	t.Helper()
	var msg map[string]any
	require.Eventually(t, func() bool {
		out := sqsCall(t, endpoint, "ReceiveMessage", map[string]any{
			"QueueUrl": url, "MaxNumberOfMessages": 1, "WaitTimeSeconds": 1,
			"MessageAttributeNames": []string{"All"}, "AttributeNames": []string{"All"},
		})
		msgs, _ := out["Messages"].([]any)
		if len(msgs) == 0 {
			return false
		}
		msg = msgs[0].(map[string]any)
		return true
	}, 30*time.Second, 200*time.Millisecond, "nothing reached the DLQ")
	return msg
}

func attr(msg map[string]any, name string) string {
	attrs, _ := msg["MessageAttributes"].(map[string]any)
	a, _ := attrs[name].(map[string]any)
	v, _ := a["StringValue"].(string)
	return v
}

// A Glue-framed TenantMembershipsPurged whose data violates the embedded
// schema is forwarded to the DLQ on its FIRST delivery, with
// DLQReason=schema_violation, decoded (no dataschema), and never runs the
// cascade. SQS's own redrive would need five deliveries.
func TestConsumer_SchemaViolationForwardedToDLQ(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping floci integration test in short mode")
	}
	endpoint := startFloci(t)
	queueURL, dlqURL := newQueueWithDLQ(t, endpoint)

	tenantID := uuid.NewString()
	body := envelopeBody(t, tenantID, true)
	var env map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &env))
	// Re-frame data without the required tenant_id.
	bad := []byte(`{"actor_id":"` + uuid.NewString() + `"}`)
	version := uuid.New()
	framed := append([]byte{0x03, 0x00}, version[:]...)
	framed = append(framed, bad...)
	data, err := json.Marshal(framed)
	require.NoError(t, err)
	env["data"] = json.RawMessage(data)
	env["dataschema"] = version.String()
	raw, err := json.Marshal(env)
	require.NoError(t, err)
	sqsCall(t, endpoint, "SendMessage", map[string]any{"QueueUrl": queueURL, "MessageBody": string(raw)})

	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	require.NoError(t, err)
	validator, err := consumeradapter.NewSchemaValidator()
	require.NoError(t, err)
	dlq, err := events.NewSQSDLQPublisher(events.DLQConfig{Region: "ap-south-1", EndpointURL: endpoint, ConsumerName: consumeradapter.ConsumerName})
	require.NoError(t, err)
	cascade := &countingCascade{}
	c := consumeradapter.NewOffboardingConsumer(cascade, metrics, &errLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	startConsumer(t, endpoint, queueURL, c.Pipeline(context.Background(), consumeradapter.PipelineConfig{
		Ledger: &memLedger{}, Validator: validator, DLQ: dlq, QueueURL: queueURL,
	}), &errLogger{})

	msg := receiveDLQ(t, endpoint, dlqURL)
	assert.Equal(t, observability.DLQReasonSchemaViolation, attr(msg, events.DLQAttrReason))
	assert.Equal(t, "TenantMembershipsPurged", attr(msg, events.DLQAttrEventType))
	assert.Equal(t, consumeradapter.ConsumerName, attr(msg, events.DLQAttrConsumerName))

	var forwarded map[string]any
	require.NoError(t, json.Unmarshal([]byte(msg["Body"].(string)), &forwarded))
	assert.Empty(t, forwarded["dataschema"], "dataschema must be cleared so a redrive is not decoded twice")
	assert.Equal(t, env["id"], forwarded["id"])
	assert.JSONEq(t, string(bad), mustJSON(t, forwarded["data"]), "data must be forwarded Glue-decoded")

	require.Eventually(t, func() bool { return queueDepth(t, endpoint, queueURL) == "0" }, 30*time.Second, 200*time.Millisecond, "source message not acknowledged")
	assert.Zero(t, cascade.calls.Load(), "a schema violation must never run the cascade")
	mfs, err := reg.Gather()
	require.NoError(t, err)
	var forwards float64
	for _, mf := range mfs {
		if mf.GetName() != "iam_group_mapping_dead_lettered_messages_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "reason" && l.GetValue() == observability.DLQReasonSchemaViolation {
					forwards += m.GetCounter().GetValue()
				}
			}
		}
	}
	assert.EqualValues(t, 1, forwards, "forwarded once, on the first delivery, not after SQS redrive")
}

// A valid purge through the same pipeline runs the cascade and never
// touches the DLQ.
func TestConsumer_ValidPurgeThroughPipeline(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping floci integration test in short mode")
	}
	endpoint := startFloci(t)
	queueURL, dlqURL := newQueueWithDLQ(t, endpoint)
	sqsCall(t, endpoint, "SendMessage", map[string]any{"QueueUrl": queueURL, "MessageBody": envelopeBody(t, uuid.NewString(), true)})

	validator, err := consumeradapter.NewSchemaValidator()
	require.NoError(t, err)
	dlq, err := events.NewSQSDLQPublisher(events.DLQConfig{Region: "ap-south-1", EndpointURL: endpoint})
	require.NoError(t, err)
	cascade := &countingCascade{}
	c := consumeradapter.NewOffboardingConsumer(cascade, nil, &errLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	startConsumer(t, endpoint, queueURL, c.Pipeline(context.Background(), consumeradapter.PipelineConfig{
		Ledger: &memLedger{}, Validator: validator, DLQ: dlq, QueueURL: queueURL,
	}), &errLogger{})

	require.Eventually(t, func() bool { return cascade.calls.Load() == 1 }, 30*time.Second, 200*time.Millisecond, "cascade never ran")
	require.Eventually(t, func() bool { return queueDepth(t, endpoint, queueURL) == "0" }, 30*time.Second, 200*time.Millisecond)
	assert.Equal(t, "0", queueDepth(t, endpoint, dlqURL))
}

// ITEM 1's counterfactual: the same Glue-framed purge that
// TestConsumer_GlueEncodedPurge_ReachesHandler delivers never reaches the
// handler once WithConsumerCodec is left out of the options.
func TestConsumer_WithoutGlueCodec_NeverReachesHandler(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping floci integration test in short mode")
	}
	endpoint := startFloci(t)
	queueURL, _ := newQueueWithDLQ(t, endpoint)
	sqsCall(t, endpoint, "SendMessage", map[string]any{"QueueUrl": queueURL, "MessageBody": envelopeBody(t, uuid.NewString(), true)})

	var calls atomic.Int32
	cons, err := events.NewSQSConsumer(
		events.SQSConfig{QueueURL: queueURL, Region: "ap-south-1", EndpointURL: endpoint, MaxMessages: 1, WaitSeconds: 1},
		func(context.Context, events.Envelope[json.RawMessage]) error { calls.Add(1); return nil },
		events.WithConcurrency(1), events.WithVisibilityTimeout(time.Second),
	)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = cons.Start(ctx) }()
	t.Cleanup(func() { cancel(); _ = cons.Stop() })

	time.Sleep(8 * time.Second) // several receive cycles at a 1s visibility timeout
	assert.Zero(t, calls.Load(), "without GlueDecodeCodec a Glue-framed payload must never reach the handler")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
