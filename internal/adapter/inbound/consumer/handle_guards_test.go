package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// rawConsumer is OffboardingConsumer.Handle itself, with real metrics on
// reg — without Pipeline's rejectMalformed and inbox in front, which would
// otherwise catch these envelopes first. Handle must still guard on its
// own: it is the method that deletes a tenant's configuration.
func rawConsumer(t *testing.T) (*consumer.OffboardingConsumer, *fakeOffboardingService, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	svc := &fakeOffboardingService{}
	return consumer.NewOffboardingConsumer(svc, metrics, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test")), svc, reg
}

func TestHandleDirect_EmptyTypeIsMalformed(t *testing.T) {
	c, svc, _ := rawConsumer(t)
	err := c.Handle(context.Background(), envelope(uuid.NewString(), "", uuid.NewString()))
	if !errors.Is(err, consumer.ErrMalformedEnvelope) {
		t.Fatalf("got %v, want ErrMalformedEnvelope", err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("a type-less envelope must never purge, got %d cascades", len(svc.calls))
	}
}

func TestHandleDirect_InvalidOrNilEventIDIsMalformed(t *testing.T) {
	c, svc, _ := rawConsumer(t)
	for _, id := range []string{"not-a-uuid", uuid.Nil.String(), ""} {
		err := c.Handle(context.Background(), envelope(id, "TenantMembershipsPurged", uuid.NewString()))
		if !errors.Is(err, consumer.ErrMalformedEnvelope) {
			t.Fatalf("id %q: got %v, want ErrMalformedEnvelope", id, err)
		}
	}
	if len(svc.calls) != 0 {
		t.Fatalf("a malformed id must never purge, got %d cascades", len(svc.calls))
	}
}

// An unwired event type is acknowledged and counted on
// iam_group_mapping_unknown_event_acknowledged_total{consumer,event_type}.
func TestHandleDirect_UnknownTypeCountedAndAcked(t *testing.T) {
	c, svc, reg := rawConsumer(t)
	if err := c.Handle(context.Background(), envelope(uuid.NewString(), "TenantRenamed", uuid.NewString())); err != nil {
		t.Fatalf("unknown type must be acknowledged, got %v", err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("unknown type must not purge, got %d cascades", len(svc.calls))
	}
	got := count(t, reg, "iam_group_mapping_unknown_event_acknowledged_total",
		map[string]string{"consumer": consumer.ConsumerName, "event_type": "TenantRenamed"})
	if got != 1 {
		t.Fatalf("unknown_event_acknowledged_total = %v, want 1", got)
	}
}

// A reject whose envelope cannot be encoded for the DLQ (a timestamp past
// year 9999 has no RFC 3339 form) is not acked: the reject and the encode
// error both come back, so SQS retry and redrive still move it, and nothing
// is sent or counted as dead-lettered.
func TestPipeline_UnencodableEnvelopeFallsBackToRedrive(t *testing.T) {
	f := newPipeline(t, true)
	env := purge(uuid.NewString(), `{}`) // schema violation: tenant_id missing
	env.Timestamp = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	err := f.h(context.Background(), env)
	if !errors.Is(err, consumer.ErrSchemaViolation) {
		t.Fatalf("got %v, want the original ErrSchemaViolation", err)
	}
	var mErr *json.MarshalerError
	if !errors.As(err, &mErr) {
		t.Fatalf("got %v, want the envelope encode error joined in", err)
	}
	if n := len(f.dlq.Sent()); n != 0 {
		t.Fatalf("nothing may be sent to the DLQ, got %d", n)
	}
	if got := count(t, f.reg, deadLettered, dlqLabel(observability.DLQReasonSchemaViolation)); got != 0 {
		t.Errorf("an unsent message must not count as dead-lettered: %v", got)
	}
}
