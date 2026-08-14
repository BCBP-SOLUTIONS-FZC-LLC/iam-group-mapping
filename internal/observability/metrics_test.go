package observability

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// failingMeter wraps a no-op Meter but returns errFail from exactly one
// named instrument constructor, so each of NewMetrics' five sequential
// error-propagation branches can be exercised independently — the real
// OTel SDK meter never errors on well-formed, distinctly-named instrument
// registration, so there is no way to trigger these branches through the
// public API alone.
type failingMeter struct {
	noop.Meter
	failOn string
}

var errFail = errors.New("instrument registration failed")

func (m failingMeter) Int64Counter(name string, _ ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	if name == m.failOn {
		return nil, errFail
	}
	return noop.Meter{}.Int64Counter(name)
}

func (m failingMeter) Float64Histogram(name string, _ ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	if name == m.failOn {
		return nil, errFail
	}
	return noop.Meter{}.Float64Histogram(name)
}

func (m failingMeter) Float64ObservableGauge(name string, _ ...metric.Float64ObservableGaugeOption) (metric.Float64ObservableGauge, error) {
	if name == m.failOn {
		return nil, errFail
	}
	return noop.Meter{}.Float64ObservableGauge(name)
}

func TestNewMetrics_PropagatesEachInstrumentError(t *testing.T) {
	names := []string{
		"group_mapping_requests_total",
		"group_mapping_request_duration_seconds",
		"group_mapping_writes_total",
		"group_mapping_resolution_calls_total",
		"group_mapping_tenant_offboarding_cascade_total",
		"group_mapping_cache_hit_ratio",
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			_, err := NewMetrics(failingMeter{failOn: name})
			if !errors.Is(err, errFail) {
				t.Fatalf("expected errFail when %q registration fails, got %v", name, err)
			}
		})
	}
}

func TestNewMetrics_Success(t *testing.T) {
	m, err := NewMetrics(noop.Meter{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	ctx := context.Background()
	m.RecordRequest(ctx, "GET", "/healthz", 200)
	m.RecordRequestDuration(ctx, "GET", "/healthz", 0.01)
	m.RecordWrite(ctx, "dept_role", "success")
	m.RecordResolutionCall(ctx, "success")
	m.RecordOffboardingCascade(ctx, "success")
}

// recordingObserver captures every (key, value) observation passed to
// Observe, so observeCacheHitRatio's callback body — which reports one
// value per cache region — can be tested directly without a real SDK
// reader driving the collection cycle.
type recordingObserver struct {
	noop.Float64Observer
	byKey map[string]float64
}

func newRecordingObserver() *recordingObserver {
	return &recordingObserver{byKey: map[string]float64{}}
}

func (o *recordingObserver) Observe(v float64, opts ...metric.ObserveOption) {
	attrs := metric.NewObserveConfig(opts).Attributes()
	key, _ := attrs.Value(attribute.Key("key"))
	o.byKey[key.AsString()] = v
}

func TestObserveCacheHitRatio(t *testing.T) {
	m, err := NewMetrics(noop.Meter{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	obs := newRecordingObserver()
	if err := m.observeCacheHitRatio(context.Background(), obs); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if obs.byKey[CacheKeyDepartments] != 0 || obs.byKey[CacheKeyMappings] != 0 {
		t.Fatalf("expected 0 for both keys with no hits/misses recorded yet, got %+v", obs.byKey)
	}

	m.RecordCacheHit(CacheKeyMappings, true)
	m.RecordCacheHit(CacheKeyMappings, true)
	m.RecordCacheHit(CacheKeyMappings, false)
	m.RecordCacheHit(CacheKeyDepartments, true)
	m.RecordCacheHit("unknown-key", true) // silently ignored, no panic

	obs2 := newRecordingObserver()
	if err := m.observeCacheHitRatio(context.Background(), obs2); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := obs2.byKey[CacheKeyMappings], 2.0/3.0; got != want {
		t.Fatalf("expected gm:mappings hit ratio %v, got %v", want, got)
	}
	if got, want := obs2.byKey[CacheKeyDepartments], 1.0; got != want {
		t.Fatalf("expected gm:departments hit ratio %v, got %v", want, got)
	}
}

func TestLogFieldConstants(t *testing.T) {
	// These are the shared slog field names every layer of this service
	// logs under; a rename here is a breaking change to log aggregation
	// queries, so pin the exact values.
	cases := map[string]string{
		LogFieldTraceID:   "trace_id",
		LogFieldRequestID: "request_id",
		LogFieldTenantID:  "tenant_id",
		LogFieldUserID:    "user_id",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("expected %q, got %q", want, got)
		}
	}
}
