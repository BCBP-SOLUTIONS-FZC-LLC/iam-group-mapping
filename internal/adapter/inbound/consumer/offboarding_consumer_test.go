package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// fakeOffboardingService records how many times it was invoked, and for
// which tenants, so tests can assert on idempotency/retry behavior.
type fakeOffboardingService struct {
	calls  []uuid.UUID
	events []port.PurgeEvent
	err    error
}

func (f *fakeOffboardingService) HandleTenantOffboarded(_ context.Context, tenantID uuid.UUID, event port.PurgeEvent) error {
	f.calls = append(f.calls, tenantID)
	f.events = append(f.events, event)
	return f.err
}

// fakeIdempotencyStore is an in-memory platform-events inbox.Ledger.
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

func (f *fakeIdempotencyStore) MarkProcessed(_ context.Context, eventID uuid.UUID) error {
	f.markCalls++
	if f.markErr != nil {
		return f.markErr
	}
	f.processed[eventID] = true
	return nil
}

func (f *fakeIdempotencyStore) Consumer() string { return consumer.ConsumerName }

// testConsumer is the consumer's Pipeline over the fake ledger, without
// schema validation or DLQ routing (pipeline_test.go covers those), so
// these tests exercise Handle's own checks.
type testConsumer struct {
	*consumer.OffboardingConsumer
	handle events.Handler
}

func (tc testConsumer) Handle(ctx context.Context, env events.Envelope[json.RawMessage]) error {
	return tc.handle(ctx, env)
}

func newTestConsumer(svc *fakeOffboardingService, store *fakeIdempotencyStore) testConsumer {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	c := consumer.NewOffboardingConsumer(svc, nil, nil, tracer)
	h, err := c.Pipeline(context.Background(), consumer.PipelineConfig{Ledger: store})
	if err != nil {
		panic(err) // no DLQ, so Pipeline cannot fail
	}
	return testConsumer{OffboardingConsumer: c, handle: h}
}

// envelope builds a platform-events Envelope carrying only the fields
// OffboardingConsumer.Handle actually reads (ID/Type/TenantID) —
// TenantMembershipsPurged has no additional payload fields this cascade
// needs beyond TenantID (see offboarding_consumer.go).
func envelope(eventID, eventType, tenantID string) events.Envelope[json.RawMessage] {
	return events.Envelope[json.RawMessage]{
		ID:        eventID,
		Type:      eventType,
		TenantID:  tenantID,
		Timestamp: time.Now().UTC(),
	}
}

func TestHandle_ProcessesNewEvent(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	tenantID := uuid.New()

	err := c.Handle(context.Background(), envelope(eventID.String(), "TenantMembershipsPurged", tenantID.String()))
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

// The purge's audit entry is keyed by the event id and dated by the
// envelope's time, so the consumer hands both to the service.
func TestHandle_PassesTheEventToTheCascade(t *testing.T) {
	svc := &fakeOffboardingService{}
	c := newTestConsumer(svc, newFakeIdempotencyStore())
	eventID := uuid.New()
	env := envelope(eventID.String(), "TenantMembershipsPurged", uuid.NewString())
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(svc.events) != 1 || svc.events[0].ID != eventID || !svc.events[0].OccurredAt.Equal(env.Timestamp) {
		t.Fatalf("expected the event id and time, got %+v", svc.events)
	}
}

func TestHandle_DuplicateEvent_SkipsCascade(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	tenantID := uuid.New()
	env := envelope(eventID.String(), "TenantMembershipsPurged", tenantID.String())

	// First delivery: processes normally.
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error on first delivery: %v", err)
	}
	// Second delivery of the SAME event id (e.g. SQS at-least-once
	// redelivery after a successful-but-unacked processing): must not
	// re-run the cascade.
	if err := c.Handle(context.Background(), env); err != nil {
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
	env := envelope(eventID.String(), "TenantMembershipsPurged", tenantID.String())

	err := c.Handle(context.Background(), env)
	if err == nil {
		t.Fatal("expected error to propagate so the message is left for redelivery")
	}
	if store.processed[eventID] {
		t.Fatal("expected event NOT to be marked processed after a failed cascade")
	}

	// Simulate redelivery (message left on queue since Handle returned an
	// error): this time the downstream dependency recovers.
	svc.err = nil
	err = c.Handle(context.Background(), env)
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

func TestHandle_InvalidEventID_ReturnsError(t *testing.T) {
	c := newTestConsumer(&fakeOffboardingService{}, newFakeIdempotencyStore())

	err := c.Handle(context.Background(), envelope("not-a-uuid", "TenantMembershipsPurged", uuid.New().String()))
	if err == nil {
		t.Fatal("expected error for a malformed envelope id")
	}
}

func TestHandle_MissingIdentifiers_ReturnsError(t *testing.T) {
	c := newTestConsumer(&fakeOffboardingService{}, newFakeIdempotencyStore())

	// The literal nil UUID parses successfully via uuid.Parse but is still
	// uuid.Nil, so this exercises the explicit nil check rather than the
	// parse-error branch covered by TestHandle_InvalidEventID_ReturnsError.
	err := c.Handle(context.Background(), envelope(
		"00000000-0000-0000-0000-000000000000", "TenantMembershipsPurged", uuid.New().String(),
	))
	if err == nil {
		t.Fatal("expected error for a nil event id")
	}
}

func TestHandle_IsProcessedError_ReturnsError(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	store.isProcessErr = errors.New("idempotency store unavailable")
	c := newTestConsumer(svc, store)

	env := envelope(uuid.New().String(), "TenantMembershipsPurged", uuid.New().String())
	err := c.Handle(context.Background(), env)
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
	env := envelope(eventID.String(), "TenantMembershipsPurged", uuid.New().String())
	err := c.Handle(context.Background(), env)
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

func TestHandle_UnknownEventType_AcknowledgedAndDeduped(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	eventID := uuid.New()
	env := envelope(eventID.String(), "SomethingElse", uuid.New().String())
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("expected no cascade for an unrecognized event type, got %d calls", len(svc.calls))
	}
	if !store.processed[eventID] {
		t.Fatal("expected unknown event to be marked processed so redelivery is a no-op")
	}

	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error on redelivery: %v", err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("expected redelivery of an unknown type not to run the cascade, got %d calls", len(svc.calls))
	}
	// The inbox dedups the redelivery before Handle runs, so the ID is
	// recorded exactly once.
	if store.markCalls != 1 {
		t.Fatalf("expected the redelivery deduped by the inbox (one MarkProcessed), got %d", store.markCalls)
	}
}

func TestHandle_UnknownEventType_InvalidID_ReturnsError(t *testing.T) {
	c := newTestConsumer(&fakeOffboardingService{}, newFakeIdempotencyStore())
	err := c.Handle(context.Background(), envelope("not-a-uuid", "SomethingElse", uuid.New().String()))
	if err == nil {
		t.Fatal("expected error for an unknown type with a malformed envelope id")
	}
}

// TestHandle_EmptyType_NeverPurges guards against a type-less envelope
// being treated as TenantMembershipsPurged: it must error (so it reaches
// the DLQ) and never run the cascade or be marked processed.
func TestHandle_EmptyType_NeverPurges(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	err := c.Handle(context.Background(), envelope(uuid.New().String(), "", uuid.New().String()))
	if err == nil {
		t.Fatal("expected an error for an envelope with no type")
	}
	if len(svc.calls) != 0 || store.markCalls != 0 {
		t.Fatalf("expected no cascade and no MarkProcessed, got calls=%d marks=%d", len(svc.calls), store.markCalls)
	}
}

// TestHandle_PayloadTenantMismatch_NeverPurges verifies an event whose
// payload names a different tenant than its envelope is rejected.
func TestHandle_PayloadTenantMismatch_NeverPurges(t *testing.T) {
	svc := &fakeOffboardingService{}
	c := newTestConsumer(svc, newFakeIdempotencyStore())

	env := envelope(uuid.New().String(), "TenantMembershipsPurged", uuid.New().String())
	env.Payload = json.RawMessage(`{"tenant_id":"` + uuid.New().String() + `"}`)
	if err := c.Handle(context.Background(), env); err == nil {
		t.Fatal("expected an error for a payload/envelope tenant_id mismatch")
	}
	if len(svc.calls) != 0 {
		t.Fatalf("expected no cascade, got %d", len(svc.calls))
	}
}

// TestHandle_PayloadChecks verifies which payload shapes are accepted.
func TestHandle_PayloadChecks(t *testing.T) {
	tenantID := uuid.New()
	cases := map[string]struct {
		payload string
		wantErr bool
	}{
		"absent":         {"", false},
		"null":           {"null", false},
		"no tenant_id":   {`{"actor_id":"x"}`, false},
		"matching":       {`{"tenant_id":"` + tenantID.String() + `"}`, false},
		"not an object":  {`[1,2]`, true},
		"invalid tenant": {`{"tenant_id":"nope"}`, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := &fakeOffboardingService{}
			c := newTestConsumer(svc, newFakeIdempotencyStore())
			env := envelope(uuid.New().String(), "TenantMembershipsPurged", tenantID.String())
			if tc.payload != "" {
				env.Payload = json.RawMessage(tc.payload)
			}
			err := c.Handle(context.Background(), env)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
			if !tc.wantErr && len(svc.calls) != 1 {
				t.Fatalf("expected the cascade to run once, got %d", len(svc.calls))
			}
		})
	}
}

// TestHandle_StalePurge_NeverReplays: a purge older than the dedup window
// (a DLQ redrive, say) could wipe a re-onboarded tenant, so it goes to the
// DLQ instead; a recent or undated one still cascades.
func TestHandle_StalePurge_NeverReplays(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)

	env := envelope(uuid.New().String(), "TenantMembershipsPurged", uuid.New().String())
	env.Timestamp = time.Now().Add(-9 * 24 * time.Hour)
	if err := c.Handle(context.Background(), env); err == nil {
		t.Fatal("expected a stale purge to be refused")
	}
	if len(svc.calls) != 0 || store.markCalls != 0 {
		t.Fatalf("expected no cascade and no MarkProcessed, got calls=%d marks=%d", len(svc.calls), store.markCalls)
	}

	undated := envelope(uuid.New().String(), "TenantMembershipsPurged", uuid.New().String())
	undated.Timestamp = time.Time{}
	if err := c.Handle(context.Background(), undated); err != nil {
		t.Fatalf("an undated purge must still cascade: %v", err)
	}
	if len(svc.calls) != 1 {
		t.Fatalf("expected one cascade, got %d", len(svc.calls))
	}

	// An operator-confirmed stale event is allowed through.
	eventID := uuid.MustParse(env.ID)
	c.AllowStaleEvents([]uuid.UUID{eventID})
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("an overridden stale purge must cascade: %v", err)
	}
	if len(svc.calls) != 2 || !store.processed[eventID] {
		t.Fatalf("expected the overridden purge applied and marked, calls=%d", len(svc.calls))
	}
}

// TestHandle_StaleDuplicate_AckedNotRefused: a late redelivery of a purge
// already applied is a duplicate, acked quietly — not refused to the DLQ.
func TestHandle_StaleDuplicate_AckedNotRefused(t *testing.T) {
	svc := &fakeOffboardingService{}
	store := newFakeIdempotencyStore()
	c := newTestConsumer(svc, store)
	env := envelope(uuid.New().String(), "TenantMembershipsPurged", uuid.New().String())
	env.Timestamp = time.Now().Add(-9 * 24 * time.Hour)
	store.processed[uuid.MustParse(env.ID)] = true
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("expected a stale duplicate to be acked, got %v", err)
	}
	if len(svc.calls) != 0 {
		t.Fatalf("expected no cascade, got %d", len(svc.calls))
	}
}
