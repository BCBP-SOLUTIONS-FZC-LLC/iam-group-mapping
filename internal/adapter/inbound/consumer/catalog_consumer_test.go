package consumer_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/inbound/consumer"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/core/domain"
	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/pkg/events"
)

// fakeCache records calls to InvalidateDepartments so tests can assert on
// invocation count and inject errors. All other port.Cache methods are stubs —
// CatalogConsumer never calls them.
type fakeCache struct {
	invalidateCalls int
	invalidateErr   error
}

func (f *fakeCache) InvalidateDepartments(_ context.Context) error {
	f.invalidateCalls++
	return f.invalidateErr
}

func (f *fakeCache) GetDepartments(_ context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *fakeCache) SetDepartments(_ context.Context, _ []domain.DepartmentValidity) error {
	return nil
}
func (f *fakeCache) GetDepartmentsStale(_ context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *fakeCache) SetDepartmentsStale(_ context.Context, _ []domain.DepartmentValidity) error {
	return nil
}
func (f *fakeCache) GetMappings(_ context.Context, _ uuid.UUID) (domain.GroupResolution, bool, error) {
	return domain.GroupResolution{}, false, nil
}
func (f *fakeCache) SetMappings(_ context.Context, _ uuid.UUID, _ domain.GroupResolution) error {
	return nil
}
func (f *fakeCache) InvalidateMappings(_ context.Context, _ uuid.UUID) error { return nil }
func (f *fakeCache) Ping(_ context.Context) error                            { return nil }

func newTestCatalogConsumer(cache *fakeCache, store *fakeIdempotencyStore) *consumer.CatalogConsumer {
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	return consumer.NewCatalogConsumer(cache, store, nil, nil, tracer)
}

// ── Tests ─────────────────────────────────────────────────────────────────────

// catEnv wraps the shared envelope() helper with an empty TenantID —
// DepartmentCatalogChanged is global, not tenant-scoped.
func catEnv(eventID, eventType string) events.Envelope[json.RawMessage] {
	return envelope(eventID, eventType, "")
}

func TestCatalogHandle_ProcessesNewEvent(t *testing.T) {
	cache := &fakeCache{}
	store := newFakeIdempotencyStore()
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	err := c.Handle(context.Background(), catEnv(eventID.String(), "DepartmentCatalogChanged"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateCalls != 1 {
		t.Fatalf("expected InvalidateDepartments called once, got %d", cache.invalidateCalls)
	}
	if !store.processed[eventID] {
		t.Fatal("expected event to be marked processed after successful invalidation")
	}
}

func TestCatalogHandle_DuplicateEvent_SkipsInvalidation(t *testing.T) {
	cache := &fakeCache{}
	store := newFakeIdempotencyStore()
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	env := catEnv(eventID.String(), "DepartmentCatalogChanged")

	// First delivery — normal processing.
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error on first delivery: %v", err)
	}
	// Second delivery of the same event ID (SQS at-least-once redelivery).
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error on duplicate delivery: %v", err)
	}

	if cache.invalidateCalls != 1 {
		t.Fatalf("expected InvalidateDepartments called exactly once despite 2 deliveries, got %d", cache.invalidateCalls)
	}
}

func TestCatalogHandle_InvalidateDepartmentsError_DoesNotMarkProcessed(t *testing.T) {
	cache := &fakeCache{invalidateErr: errors.New("valkey unavailable")}
	store := newFakeIdempotencyStore()
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	env := catEnv(eventID.String(), "DepartmentCatalogChanged")

	err := c.Handle(context.Background(), env)
	if err == nil {
		t.Fatal("expected error to propagate so the message is left for redelivery")
	}
	if store.processed[eventID] {
		t.Fatal("expected event NOT to be marked processed after a failed cache invalidation")
	}
}

func TestCatalogHandle_InvalidateDepartmentsError_AllowsRetry(t *testing.T) {
	cache := &fakeCache{invalidateErr: errors.New("valkey unavailable")}
	store := newFakeIdempotencyStore()
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	env := catEnv(eventID.String(), "DepartmentCatalogChanged")

	// First attempt — cache unavailable.
	if err := c.Handle(context.Background(), env); err == nil {
		t.Fatal("expected error on first attempt")
	}

	// Simulate recovery — redelivery must succeed.
	cache.invalidateErr = nil
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error on retry: %v", err)
	}
	if cache.invalidateCalls != 2 {
		t.Fatalf("expected 2 total InvalidateDepartments calls (1 failed + 1 success), got %d", cache.invalidateCalls)
	}
	if !store.processed[eventID] {
		t.Fatal("expected event to be marked processed after successful retry")
	}
}

func TestCatalogHandle_InvalidEventID_ReturnsError(t *testing.T) {
	c := newTestCatalogConsumer(&fakeCache{}, newFakeIdempotencyStore())

	err := c.Handle(context.Background(), catEnv("not-a-uuid", "DepartmentCatalogChanged"))
	if err == nil {
		t.Fatal("expected error for a malformed envelope id")
	}
}

func TestCatalogHandle_NilEventID_ReturnsError(t *testing.T) {
	c := newTestCatalogConsumer(&fakeCache{}, newFakeIdempotencyStore())

	// uuid.Nil parses successfully but must be explicitly rejected.
	err := c.Handle(context.Background(), catEnv(
		"00000000-0000-0000-0000-000000000000", "DepartmentCatalogChanged",
	))
	if err == nil {
		t.Fatal("expected error for a nil event id")
	}
}

func TestCatalogHandle_IsProcessedError_ReturnsError(t *testing.T) {
	cache := &fakeCache{}
	store := newFakeIdempotencyStore()
	store.isProcessErr = errors.New("idempotency store unavailable")
	c := newTestCatalogConsumer(cache, store)

	err := c.Handle(context.Background(), catEnv(uuid.New().String(), "DepartmentCatalogChanged"))
	if err == nil {
		t.Fatal("expected the IsProcessed error to propagate")
	}
	if cache.invalidateCalls != 0 {
		t.Fatalf("expected no invalidation attempt when the idempotency check itself fails, got %d calls", cache.invalidateCalls)
	}
}

func TestCatalogHandle_MarkProcessedError_ReturnsError(t *testing.T) {
	cache := &fakeCache{}
	store := newFakeIdempotencyStore()
	store.markErr = errors.New("idempotency store unavailable")
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	env := catEnv(eventID.String(), "DepartmentCatalogChanged")

	err := c.Handle(context.Background(), env)
	if err == nil {
		t.Fatal("expected the MarkProcessed error to propagate so the message is redelivered")
	}
	// Cache invalidation ran — error is in the bookkeeping step, not the work.
	if cache.invalidateCalls != 1 {
		t.Fatalf("expected InvalidateDepartments to have run once, got %d", cache.invalidateCalls)
	}
	if store.processed[eventID] {
		t.Fatal("expected the event NOT to be recorded as processed when MarkProcessed errored")
	}
}

func TestCatalogHandle_EmptyEventType_TreatedAsDepartmentCatalogChanged(t *testing.T) {
	// An empty Type field falls through to the main handler path (the guard
	// only fires when Type is non-empty AND not "DepartmentCatalogChanged").
	cache := &fakeCache{}
	store := newFakeIdempotencyStore()
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	if err := c.Handle(context.Background(), catEnv(eventID.String(), "")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateCalls != 1 {
		t.Fatalf("expected InvalidateDepartments called once for empty type, got %d", cache.invalidateCalls)
	}
}

func TestCatalogHandle_UnknownEventType_AcknowledgedAndDeduped(t *testing.T) {
	cache := &fakeCache{}
	store := newFakeIdempotencyStore()
	c := newTestCatalogConsumer(cache, store)

	eventID := uuid.New()
	env := catEnv(eventID.String(), "SomeFutureEvent")

	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateCalls != 0 {
		t.Fatalf("expected no invalidation for an unrecognized event type, got %d calls", cache.invalidateCalls)
	}
	if !store.processed[eventID] {
		t.Fatal("expected unknown event to be marked processed so redelivery is a no-op")
	}

	// Second delivery of the same unknown event.
	if err := c.Handle(context.Background(), env); err != nil {
		t.Fatalf("unexpected error on redelivery: %v", err)
	}
	if cache.invalidateCalls != 0 {
		t.Fatalf("expected still no invalidation on redelivery of unknown type, got %d", cache.invalidateCalls)
	}
	if store.markCalls != 2 {
		t.Fatalf("expected MarkProcessed on both deliveries (second is ON CONFLICT no-op), got %d", store.markCalls)
	}
}

func TestCatalogHandle_UnknownEventType_InvalidID_ReturnsError(t *testing.T) {
	c := newTestCatalogConsumer(&fakeCache{}, newFakeIdempotencyStore())

	err := c.Handle(context.Background(), catEnv("not-a-uuid", "SomeFutureEvent"))
	if err == nil {
		t.Fatal("expected error for an unknown type with a malformed envelope id")
	}
}
