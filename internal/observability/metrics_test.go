package observability

import (
	"context"
	"errors"
	"testing"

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

// recordingObserver captures every value passed to Observe, so
// observeCacheHitRatio's callback body can be tested directly without a
// real SDK reader driving the collection cycle.
type recordingObserver struct {
	noop.Float64Observer
	got float64
}

func (o *recordingObserver) Observe(v float64, _ ...metric.ObserveOption) { o.got = v }

func TestObserveCacheHitRatio(t *testing.T) {
	m, err := NewMetrics(noop.Meter{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	obs := &recordingObserver{}
	if err := m.observeCacheHitRatio(context.Background(), obs); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if obs.got != 0 {
		t.Fatalf("expected 0 with no hits/misses recorded yet, got %v", obs.got)
	}

	m.RecordCacheHit(true)
	m.RecordCacheHit(true)
	m.RecordCacheHit(false)

	obs2 := &recordingObserver{}
	if err := m.observeCacheHitRatio(context.Background(), obs2); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := obs2.got, 2.0/3.0; got != want {
		t.Fatalf("expected hit ratio %v, got %v", want, got)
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
