package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events/mock"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// TestMain initializes gincommon's metrics identity, which
// observability.NewMetricsOn needs.
func TestMain(m *testing.M) {
	observability.InitForTest()
	os.Exit(m.Run())
}

type nopLogger struct{}

func (nopLogger) Debug(string, map[string]any) {}
func (nopLogger) Info(string, map[string]any)  {}
func (nopLogger) Warn(string, map[string]any)  {}
func (nopLogger) Error(string, map[string]any) {}

// pipelineFixture is the production pipeline (Pipeline, with the real
// embedded schemas) over fakes: a recording cascade, an in-memory inbox
// ledger and platform-events' mock DLQ publisher.
type pipelineFixture struct {
	svc   *fakeOffboardingService
	store *fakeIdempotencyStore
	dlq   *mock.DLQPublisher
	reg   *prometheus.Registry
	c     *consumer.OffboardingConsumer
	h     events.Handler
}

const testQueueURL = "https://sqs.ap-south-1.amazonaws.com/000000000000/tenant-lifecycle-groupmap-q"

func newPipeline(t *testing.T, withDLQ bool) *pipelineFixture {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	validator, err := consumer.NewSchemaValidator()
	if err != nil {
		t.Fatal(err)
	}
	f := &pipelineFixture{svc: &fakeOffboardingService{}, store: newFakeIdempotencyStore(), dlq: &mock.DLQPublisher{}, reg: reg}
	f.c = consumer.NewOffboardingConsumer(f.svc, metrics, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	cfg := consumer.PipelineConfig{Ledger: f.store, Validator: validator, QueueURL: testQueueURL}
	if withDLQ {
		cfg.DLQ = f.dlq
	}
	h, err := f.c.Pipeline(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.h = h
	return f
}

// purge is a valid TenantMembershipsPurged whose data is payload.
func purge(tenantID, payload string) events.Envelope[json.RawMessage] {
	env := envelope(uuid.NewString(), "TenantMembershipsPurged", tenantID)
	env.Payload = json.RawMessage(payload)
	return env
}

func validPayload(tenantID string) string {
	return `{"tenant_id":"` + tenantID + `","actor_id":"` + uuid.NewString() + `"}`
}

// count returns name's value for the series whose labels include want.
func count(t *testing.T, reg *prometheus.Registry, name string, want map[string]string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	series:
		for _, m := range mf.GetMetric() {
			got := map[string]string{}
			for _, l := range m.GetLabel() {
				got[l.GetName()] = l.GetValue()
			}
			for k, v := range want {
				if got[k] != v {
					continue series
				}
			}
			return m.GetCounter().GetValue()
		}
	}
	t.Fatalf("%s%v not exposed", name, want)
	return 0
}

// deadLettered is the series of this service's Tier 3 DLQ counter for a
// TenantMembershipsPurged dead-lettered for reason. (The Tier 1
// platform_messages_* / platform_retry_total / platform_dlq_messages_total
// series are platform-events', recorded by its SQS consumer around the
// pipeline, not by the pipeline itself.)
const deadLettered = "iam_group_mapping_dead_lettered_messages_total"

func dlqLabel(reason string) map[string]string {
	return map[string]string{"queue": consumer.QueueName, "event_type": "TenantMembershipsPurged", "reason": reason}
}

func TestPipeline_ValidPurgeRunsCascade(t *testing.T) {
	f := newPipeline(t, true)
	tenant := uuid.NewString()
	if err := f.h(context.Background(), purge(tenant, validPayload(tenant))); err != nil {
		t.Fatal(err)
	}
	if len(f.svc.calls) != 1 || len(f.dlq.Sent()) != 0 {
		t.Fatalf("cascade calls %d, DLQ sends %d; want 1 and 0", len(f.svc.calls), len(f.dlq.Sent()))
	}
}

// Each permanent reject is forwarded with its reason and acknowledged
// (nil), and never reaches the cascade.
func TestPipeline_PermanentRejectsForwardedToDLQ(t *testing.T) {
	tenant := uuid.NewString()
	stale := purge(tenant, validPayload(tenant))
	stale.Timestamp = time.Now().Add(-9 * 24 * time.Hour)
	noType := purge(tenant, validPayload(tenant))
	noType.Type = ""
	badID := purge(tenant, validPayload(tenant))
	badID.ID = "not-a-uuid"
	badTenant := purge("nope", `{"tenant_id":"`+tenant+`"}`)

	for _, tc := range []struct {
		name   string
		env    events.Envelope[json.RawMessage]
		reason string
	}{
		{"schema violation", purge(tenant, `{"actor_id":"x"}`), observability.DLQReasonSchemaViolation},
		{"no type", noType, observability.DLQReasonMalformedEnvelope},
		{"non-UUID id", badID, observability.DLQReasonMalformedEnvelope},
		{"non-UUID tenant_id", badTenant, observability.DLQReasonMalformedEnvelope},
		{"payload tenant mismatch", purge(tenant, validPayload(uuid.NewString())), observability.DLQReasonPayloadMismatch},
		{"stale purge", stale, observability.DLQReasonStalePurge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPipeline(t, true)
			if err := f.h(context.Background(), tc.env); err != nil {
				t.Fatalf("a forwarded reject must be acknowledged, got %v", err)
			}
			sent := f.dlq.Sent()
			if len(sent) != 1 {
				t.Fatalf("DLQ sends = %d, want 1", len(sent))
			}
			if sent[0].Reason != tc.reason || sent[0].SourceQueueURL != testQueueURL {
				t.Errorf("forwarded reason %q from %q, want %q from %q", sent[0].Reason, sent[0].SourceQueueURL, tc.reason, testQueueURL)
			}
			if sent[0].Attrs[events.DLQAttrEventType] != tc.env.Type {
				t.Errorf("EventType attr %q, want %q", sent[0].Attrs[events.DLQAttrEventType], tc.env.Type)
			}
			if len(f.svc.calls) != 0 {
				t.Error("a rejected message must never run the cascade")
			}
			if tc.env.Type != "" {
				if got := count(t, f.reg, deadLettered, dlqLabel(tc.reason)); got != 1 {
					t.Errorf("%s{reason=%s} = %v, want 1", deadLettered, tc.reason, got)
				}
			}
		})
	}
}

// The forwarded body is the decoded envelope with dataschema cleared, so a
// redrive back to the source queue is not Glue-decoded twice.
func TestPipeline_DLQBodyClearsSchemaID(t *testing.T) {
	f := newPipeline(t, true)
	env := purge(uuid.NewString(), `{"actor_id":1}`)
	env.SchemaID = "00000000-0000-0000-0000-000000000009"
	if err := f.h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got events.Envelope[json.RawMessage]
	if err := json.Unmarshal(f.dlq.Sent()[0].Body, &got); err != nil {
		t.Fatal(err)
	}
	if got.SchemaID != "" || got.ID != env.ID || string(got.Payload) != string(env.Payload) {
		t.Errorf("DLQ body = %+v; want the envelope with dataschema cleared", got)
	}
}

// A payload that is not JSON cannot be embedded raw; it is forwarded as a
// JSON string holding its bytes.
func TestPipeline_NonJSONPayloadForwardedAsString(t *testing.T) {
	f := newPipeline(t, true)
	if err := f.h(context.Background(), purge(uuid.NewString(), `{not json`)); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(f.dlq.Sent()[0].Body, &got); err != nil {
		t.Fatalf("DLQ body is not JSON: %v", err)
	}
	if got.Data != `{not json` {
		t.Errorf("data = %q, want the original bytes", got.Data)
	}
}

// A failed forward returns the original reject, so the message falls back
// to SQS retry and redrive (platform-events counts the retry).
func TestPipeline_DLQSendFailureReturnsOriginalError(t *testing.T) {
	f := newPipeline(t, true)
	f.dlq.SetError(errors.New("sqs down"))
	err := f.h(context.Background(), purge(uuid.NewString(), `{}`))
	if !errors.Is(err, consumer.ErrSchemaViolation) {
		t.Fatalf("got %v, want the original ErrSchemaViolation", err)
	}
	if got := count(t, f.reg, deadLettered, dlqLabel(observability.DLQReasonSchemaViolation)); got != 0 {
		t.Errorf("an unsent message must not count as dead-lettered: %v", got)
	}
}

// A transient failure is returned untouched: retried, never forwarded.
func TestPipeline_TransientErrorPassesThrough(t *testing.T) {
	f := newPipeline(t, true)
	f.svc.err = errors.New("db down")
	tenant := uuid.NewString()
	err := f.h(context.Background(), purge(tenant, validPayload(tenant)))
	if err == nil || errors.Is(err, consumer.ErrSchemaViolation) {
		t.Fatalf("got %v, want the cascade error", err)
	}
	if len(f.dlq.Sent()) != 0 {
		t.Error("a transient error must not be forwarded")
	}
	for _, reason := range observability.DLQReasons {
		if got := count(t, f.reg, deadLettered, dlqLabel(reason)); got != 0 {
			t.Errorf("a transient error is not dead-lettered: %s{reason=%s} = %v", deadLettered, reason, got)
		}
	}
}

// A missing or malformed RedrivePolicy is a deployment error: Pipeline
// fails, so startup fails, instead of silently dropping DLQ routing.
func TestPipeline_PermanentDLQErrorFailsStartup(t *testing.T) {
	for _, kind := range []error{events.ErrDLQNotConfigured, events.ErrDLQInvalidRedrivePolicy} {
		dlq := &mock.DLQPublisher{}
		dlq.SetError(&events.DLQError{Kind: kind, SourceQueue: testQueueURL})
		c := consumer.NewOffboardingConsumer(&fakeOffboardingService{}, nil, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
		if _, err := c.Pipeline(context.Background(), consumer.PipelineConfig{Ledger: newFakeIdempotencyStore(), DLQ: dlq, QueueURL: testQueueURL}); !errors.Is(err, kind) {
			t.Errorf("Pipeline with %v = %v, want it returned", kind, err)
		}
	}
}

// A transient lookup failure at startup (IRSA not ready, throttling) keeps
// routing on: SendToDLQ resolves the DLQ again on first use.
func TestPipeline_TransientDLQErrorKeepsRouting(t *testing.T) {
	f := &pipelineFixture{svc: &fakeOffboardingService{}, store: newFakeIdempotencyStore(), dlq: &mock.DLQPublisher{}, reg: prometheus.NewRegistry()}
	metrics, err := observability.NewMetricsOn(f.reg)
	if err != nil {
		t.Fatal(err)
	}
	f.dlq.SetError(&events.DLQError{Kind: events.ErrDLQUnresolved, Cause: errors.Join(events.ErrRetryable, errors.New("throttled"))})
	f.c = consumer.NewOffboardingConsumer(f.svc, metrics, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	if f.h, err = f.c.Pipeline(context.Background(), consumer.PipelineConfig{Ledger: f.store, DLQ: f.dlq, QueueURL: testQueueURL}); err != nil {
		t.Fatalf("a transient lookup failure must not fail startup: %v", err)
	}
	f.dlq.Reset()

	env := purge(uuid.NewString(), `{}`)
	env.Type = ""
	if err := f.h(context.Background(), env); err != nil {
		t.Fatalf("the reject must still be forwarded and acknowledged, got %v", err)
	}
	if len(f.dlq.Sent()) != 1 {
		t.Fatalf("DLQ sends = %d, want 1", len(f.dlq.Sent()))
	}
}

// The pipeline emits only Tier 3 series on its registry: the Tier 1
// message family is platform-events' (registering it here as well would
// double count, since platform-events reuses an already-registered
// collector).
func TestPipeline_EmitsNoTier1Metrics(t *testing.T) {
	f := newPipeline(t, true)
	ctx := context.Background()
	tenant := uuid.NewString()
	ok := purge(tenant, validPayload(tenant))
	_ = f.h(ctx, ok)
	_ = f.h(ctx, ok) // duplicate: acknowledged by the inbox
	_ = f.h(ctx, purge(tenant, `{}`))
	f.svc.err = errors.New("transient")
	_ = f.h(ctx, purge(tenant, validPayload(tenant)))

	mfs, err := f.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if !strings.HasPrefix(mf.GetName(), "iam_group_mapping_") {
			t.Errorf("%s registered by the service; only iam_group_mapping_* belongs to it", mf.GetName())
		}
	}
	if got := count(t, f.reg, deadLettered, dlqLabel(observability.DLQReasonSchemaViolation)); got != 1 {
		t.Errorf("schema_violation = %v, want 1", got)
	}
}

// DeadLetterHandler counts the last delivery as retries_exhausted. With DLQ
// forwarding it returns nil so platform-events forwards the message; without
// it, it must return an error, or platform-events would delete the message.
func TestDeadLetterHandler_CountsRetriesExhausted(t *testing.T) {
	for _, forwarding := range []bool{true, false} {
		reg := prometheus.NewRegistry()
		metrics, err := observability.NewMetricsOn(reg)
		if err != nil {
			t.Fatal(err)
		}
		consumer.NewOffboardingConsumer(&fakeOffboardingService{}, metrics, nil, nooptrace.NewTracerProvider().Tracer("test"))
		err = consumer.DeadLetterHandler(nopLogger{}, metrics, forwarding)(context.Background(), purge(uuid.NewString(), `{}`))
		if forwarding && err != nil {
			t.Fatalf("with forwarding: got %v, want nil so platform-events forwards the message", err)
		}
		if !forwarding && err == nil {
			t.Fatal("without forwarding: nil would delete the message; want an error")
		}
		if got := count(t, reg, deadLettered, dlqLabel(observability.DLQReasonRetriesExhausted)); got != 1 {
			t.Errorf("forwarding=%v: retries_exhausted = %v, want 1", forwarding, got)
		}
	}
}

// Options adds WithDLQForwarding and the timeouts only when configured.
func TestOptions_DLQForwardingAndTimeouts(t *testing.T) {
	base := len(consumer.Options(consumer.Settings{Concurrency: 1}, nopLogger{}, nil))
	full := len(consumer.Options(consumer.Settings{
		Concurrency: 1, VisibilityTimeout: time.Minute, HandlerTimeout: 30 * time.Second,
		DrainTimeout: 35 * time.Second, DLQ: &mock.DLQPublisher{},
	}, nopLogger{}, nil))
	if full-base != 4 {
		t.Fatalf("Options added %d options for DLQ + 3 timeouts, want 4", full-base)
	}
	withDepth := len(consumer.Options(consumer.Settings{Concurrency: 1, QueueDepthInterval: time.Minute}, nopLogger{}, nil))
	if withDepth-base != 1 {
		t.Fatalf("a queue-depth interval added %d options, want 1 (WithQueueDepthMetrics)", withDepth-base)
	}
}

// Handle's own errors classify through any wrapping.
func TestHandleErrors_ArePermanentRejects(t *testing.T) {
	tenant := uuid.NewString()
	wrapped := fmt.Errorf("outer: %w", consumer.ErrStalePurge)
	if !errors.Is(wrapped, consumer.ErrStalePurge) {
		t.Fatal("sentinel lost through wrapping")
	}
	c := newTestConsumer(&fakeOffboardingService{}, newFakeIdempotencyStore())
	err := c.Handle(context.Background(), purge(tenant, validPayload(uuid.NewString())))
	if !errors.Is(err, consumer.ErrPayloadMismatch) {
		t.Fatalf("payload tenant mismatch = %v, want ErrPayloadMismatch", err)
	}
}
