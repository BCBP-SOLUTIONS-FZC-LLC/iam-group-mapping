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

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// catalogCache is a minimal port.Cache for catalog consumer tests.
type catalogCache struct {
	invalidateErr   error
	invalidateCalls int
}

func (f *catalogCache) GetDepartments(context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *catalogCache) SetDepartments(_ context.Context, _ []domain.DepartmentValidity) error {
	return nil
}
func (f *catalogCache) GetMappings(_ context.Context, _ uuid.UUID) (domain.GroupResolution, bool, error) {
	return domain.GroupResolution{}, false, nil
}
func (f *catalogCache) SetMappings(_ context.Context, _ uuid.UUID, _ domain.GroupResolution) error {
	return nil
}
func (f *catalogCache) InvalidateMappings(_ context.Context, _ uuid.UUID) error { return nil }
func (f *catalogCache) InvalidateDepartments(_ context.Context) error {
	f.invalidateCalls++
	return f.invalidateErr
}
func (f *catalogCache) GetRoles(_ context.Context, _ uuid.UUID) ([]domain.CatalogRole, bool, error) {
	return nil, false, nil
}
func (f *catalogCache) SetRoles(_ context.Context, _ uuid.UUID, _ []domain.CatalogRole) error {
	return nil
}
func (f *catalogCache) InvalidateRoles(_ context.Context, _ uuid.UUID) error { return nil }
func (f *catalogCache) Ping(context.Context) error                           { return nil }

func catalogEnv(id, eventType string) events.Envelope[json.RawMessage] {
	return events.Envelope[json.RawMessage]{
		ID:        id,
		Type:      eventType,
		Timestamp: time.Now().UTC(),
	}
}

func newCatalogConsumerUnderTest(t *testing.T) (*consumer.CatalogConsumer, *catalogCache, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	cache := &catalogCache{}
	c := consumer.NewCatalogConsumer(cache, metrics, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	return c, cache, reg
}

// TestCatalogHandle_UnknownTypeAcked verifies that an unrecognized event type
// is acknowledged (nil error) and increments the unknown-event counter.
func TestCatalogHandle_UnknownTypeAcked(t *testing.T) {
	c, cache, reg := newCatalogConsumerUnderTest(t)
	if err := c.Handle(context.Background(), catalogEnv(uuid.NewString(), "SomethingElse")); err != nil {
		t.Fatalf("unknown type must be acknowledged, got %v", err)
	}
	if cache.invalidateCalls != 0 {
		t.Fatalf("unknown type must not call InvalidateDepartments, got %d", cache.invalidateCalls)
	}
	got := count(t, reg, "iam_group_mapping_unknown_event_acknowledged_total",
		map[string]string{"consumer": consumer.CatalogConsumerName, "event_type": "SomethingElse"})
	if got != 1 {
		t.Fatalf("unknown_event_acknowledged_total = %v, want 1", got)
	}
}

// TestCatalogHandle_InvalidEventID verifies a non-UUID event ID returns an error.
func TestCatalogHandle_InvalidEventID(t *testing.T) {
	c, _, _ := newCatalogConsumerUnderTest(t)
	if err := c.Handle(context.Background(), catalogEnv("not-a-uuid", "DepartmentCatalogChanged")); err == nil {
		t.Fatal("invalid event ID must return an error")
	}
}

// TestCatalogHandle_NilUUIDRejected verifies the nil UUID is rejected.
func TestCatalogHandle_NilUUIDRejected(t *testing.T) {
	c, _, _ := newCatalogConsumerUnderTest(t)
	if err := c.Handle(context.Background(), catalogEnv(uuid.Nil.String(), "DepartmentCatalogChanged")); err == nil {
		t.Fatal("nil UUID event ID must return an error")
	}
}

// TestCatalogHandle_Success verifies the happy path: cache is invalidated and
// catalog_invalidations_total{result=success} is incremented.
func TestCatalogHandle_Success(t *testing.T) {
	c, cache, reg := newCatalogConsumerUnderTest(t)
	if err := c.Handle(context.Background(), catalogEnv(uuid.NewString(), "DepartmentCatalogChanged")); err != nil {
		t.Fatalf("happy path must succeed, got %v", err)
	}
	if cache.invalidateCalls != 1 {
		t.Fatalf("InvalidateDepartments calls = %d, want 1", cache.invalidateCalls)
	}
	if got := count(t, reg, "iam_group_mapping_catalog_invalidations_total",
		map[string]string{"result": "success"}); got != 1 {
		t.Fatalf("catalog_invalidations_total{result=success} = %v, want 1", got)
	}
}

// TestCatalogHandle_CacheError verifies a cache failure is best-effort: nil is
// returned (TTL self-heals) but catalog_invalidations_total{result=error} fires.
func TestCatalogHandle_CacheError(t *testing.T) {
	c, cache, reg := newCatalogConsumerUnderTest(t)
	cache.invalidateErr = errors.New("valkey unavailable")
	if err := c.Handle(context.Background(), catalogEnv(uuid.NewString(), "DepartmentCatalogChanged")); err != nil {
		t.Fatalf("cache error must not propagate (best-effort), got %v", err)
	}
	if got := count(t, reg, "iam_group_mapping_catalog_invalidations_total",
		map[string]string{"result": "error"}); got != 1 {
		t.Fatalf("catalog_invalidations_total{result=error} = %v, want 1", got)
	}
}

// TestCatalogHandle_NilMetrics verifies nil metrics does not panic on any path.
func TestCatalogHandle_NilMetrics(t *testing.T) {
	cache := &catalogCache{}
	c := consumer.NewCatalogConsumer(cache, nil, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	// Happy path with nil metrics.
	if err := c.Handle(context.Background(), catalogEnv(uuid.NewString(), "DepartmentCatalogChanged")); err != nil {
		t.Fatalf("nil metrics must not panic on success path, got %v", err)
	}
	// Cache error path with nil metrics.
	cache.invalidateErr = errors.New("fail")
	if err := c.Handle(context.Background(), catalogEnv(uuid.NewString(), "DepartmentCatalogChanged")); err != nil {
		t.Fatalf("nil metrics must not panic on error path, got %v", err)
	}
	// Unknown type path with nil metrics.
	if err := c.Handle(context.Background(), catalogEnv(uuid.NewString(), "UnknownType")); err != nil {
		t.Fatalf("nil metrics must not panic on unknown-type path, got %v", err)
	}
}

// TestCatalogOptions_OptionCount verifies that CatalogOptions returns exactly
// the seven expected options (WithConcurrency, WithMaxReceiveCount,
// WithDeadLetterHandler, WithConsumerCodec, WithVisibilityTimeout,
// WithHandlerTimeout, WithDrainTimeout).
func TestCatalogOptions_OptionCount(t *testing.T) {
	opts := consumer.CatalogOptions(60*time.Second, nopLogger{}, nil)
	const want = 7
	if len(opts) != want {
		t.Fatalf("CatalogOptions returned %d options, want %d", len(opts), want)
	}
}
