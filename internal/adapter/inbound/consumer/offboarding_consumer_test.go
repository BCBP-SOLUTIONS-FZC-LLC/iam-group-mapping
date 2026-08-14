package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	events "github.com/bcbp/platform-events"
)

// fakeOffboardingService records how many times it was invoked, and for
// which tenants, so tests can assert on idempotency/retry behavior.
type fakeOffboardingService struct {
	calls []uuid.UUID
	err   error
}

func (f *fakeOffboardingService) HandleTenantOffboarded(_ context.Context, tenantID uuid.UUID) error {
	f.calls = append(f.calls, tenantID)
	return f.err
}

// fakeIdempotencyStore is an in-memory port.IdempotencyStore.
type fakeIdempotencyStore struct {
	processed    map[uuid.UUID]bool
	markErr      error
	isProcessErr error
	markCalls    int
}

func newFakeIdempotencyStore() *fakeIdempotencyStore {
	return &fakeIdempotencyStore{processed: map[uuid.UUID]bool{}}
}

func (f *fakeIdempotencyStore) IsProcessed(_ context.Context, eventID uuid.UUID) (bool, error) {
	if f.isProcessErr != nil {
		return false, f.isProcessErr
	}
	return f.processed[eventID], nil
}

func (f *fakeIdempotencyStore) MarkProcessed(_ context.Context, eventID uuid.UUID, _ string, _ time.Duration) error {
	f.markCalls++
	if f.markErr != nil {
		return f.markErr
	}
	f.processed[eventID] = true
	return nil
}

func newTestConsumer(svc *fakeOffboardingService, store *fakeIdempotencyStore) *consumer.OffboardingConsumer {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	return consumer.NewOffboardingConsumer(svc, store, logger, tracer)
}

func mustMarshal(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

type payload struct {
	EventID    string    `json:"event_id"`
	EventType  string    `json:"event_type"`
	TenantID   string    `json:"tenant_id"`
	OccurredAt time.Time `json:"occurred_at"`
}

func TestHandle_ProcessesNewEvent(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	tenantID := uuid.New()
	body := mustMarshal(t, payload{EventID: eventID.String(), EventType: "TenantOffboarded", TenantID: tenantID.String(), OccurredAt: time.Now()})

	err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(svc.calls) != 1 || svc.calls[0] != tenantID {
		t.Fatalf("expected exactly one cascade call for tenant %s, got %v", tenantID, svc.calls)
	}
	if !store.processed[eventID] {
		t.Fatal("expected event to be marked processed after successful cascade")
	}
}

func TestHandle_DuplicateEvent_SkipsCascade(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	tenantID := uuid.New()
	body := mustMarshal(t, payload{EventID: eventID.String(), EventType: "TenantOffboarded", TenantID: tenantID.String(), OccurredAt: time.Now()})

	// First delivery: processes normally.
	if err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1}); err != nil {
		t.Fatalf("unexpected error on first delivery: %v", err)
	}
	// Second delivery of the SAME event_id (e.g. SQS at-least-once
	// redelivery after a successful-but-unacked processing): must not
	// re-run the cascade.
	if err := c.Handle(context.Background(), events.Message{MessageID: "m2", Body: body, ReceiveCount: 2}); err != nil {
		t.Fatalf("unexpected error on duplicate delivery: %v", err)
	}

	if len(svc.calls) != 1 {
		t.Fatalf("expected cascade to run exactly once despite 2 deliveries, got %d calls", len(svc.calls))
	}
}

func TestHandle_CascadeFailure_DoesNotMarkProcessed_AllowsRetry(t *testing.T) {
	wantErr := errors.New("db unavailable")
	svc := &fakeOffboardingService{err: wantErr}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	tenantID := uuid.New()
	body := mustMarshal(t, payload{EventID: eventID.String(), EventType: "TenantOffboarded", TenantID: tenantID.String(), OccurredAt: time.Now()})

	err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1})
	if err == nil {
		t.Fatal("expected error to propagate so the message is left for redelivery")
	}
	if store.processed[eventID] {
		t.Fatal("expected event NOT to be marked processed after a failed cascade")
	}

	// Simulate redelivery (message left on queue since Handle returned an
	// error): this time the downstream dependency recovers.
	svc.err = nil
	err = c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 2})
	if err != nil {
		t.Fatalf("unexpected error on retry: %v", err)
	}
	if len(svc.calls) != 2 {
		t.Fatalf("expected cascade to be retried (2 total attempts), got %d", len(svc.calls))
	}
	if !store.processed[eventID] {
		t.Fatal("expected event to be marked processed after the retry succeeds")
	}
}

func TestHandle_MalformedPayload_ReturnsError(t *testing.T) {
	c := newTestConsumer(&fakeOffboardingService{}, newFakeIdempotencyStore())

	err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: "not json", ReceiveCount: 1})
	if err == nil {
		t.Fatal("expected error for malformed message body")
	}
}

func TestHandle_MissingIdentifiers_ReturnsError(t *testing.T) {
	c := newTestConsumer(&fakeOffboardingService{}, newFakeIdempotencyStore())

	// An empty string doesn't even parse as a uuid.UUID, so it would be
	// caught by the JSON-unmarshal-error branch above rather than the
	// missing-identifiers check this test targets. Use the literal nil
	// UUID instead: it unmarshals successfully but is still uuid.Nil.
	body := mustMarshal(t, payload{
		EventID: "00000000-0000-0000-0000-000000000000", EventType: "TenantOffboarded",
		TenantID: uuid.New().String(), OccurredAt: time.Now(),
	})
	err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1})
	if err == nil {
		t.Fatal("expected error for a nil event_id")
	}
}

func TestHandle_IsProcessedError_ReturnsError(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	store.isProcessErr = errors.New("idempotency store unavailable")
	c := newTestConsumer(svc, store)

	body := mustMarshal(t, payload{EventID: uuid.New().String(), EventType: "TenantOffboarded", TenantID: uuid.New().String(), OccurredAt: time.Now()})
	err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1})
	if err == nil {
		t.Fatal("expected the IsProcessed error to propagate")
	}
	if len(svc.calls) != 0 {
		t.Fatalf("expected no cascade attempt when the idempotency check itself fails, got %d calls", len(svc.calls))
	}
}

func TestHandle_MarkProcessedError_ReturnsError(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	store.markErr = errors.New("idempotency store unavailable")
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	body := mustMarshal(t, payload{EventID: eventID.String(), EventType: "TenantOffboarded", TenantID: uuid.New().String(), OccurredAt: time.Now()})
	err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1})
	if err == nil {
		t.Fatal("expected the MarkProcessed error to propagate so the message is redelivered")
	}
	if len(svc.calls) != 1 {
		t.Fatalf("expected the cascade to have run once despite the mark-processed failure, got %d calls", len(svc.calls))
	}
	if store.processed[eventID] {
		t.Fatal("expected the event NOT to be recorded as processed when MarkProcessed itself errored")
	}
}

func TestHandle_UnknownEventType_Ignored(t *testing.T) {
	svc := &fakeOffboardingService{}
	c := newTestConsumer(svc, newFakeIdempotencyStore())

	body := mustMarshal(t, payload{EventID: uuid.New().String(), EventType: "SomethingElse", TenantID: uuid.New().String(), OccurredAt: time.Now()})
	if err := c.Handle(context.Background(), events.Message{MessageID: "m1", Body: body, ReceiveCount: 1}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("expected no cascade for an unrecognized event type, got %d calls", len(svc.calls))
	}
}
