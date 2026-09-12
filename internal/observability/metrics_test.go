package observability

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
)

func testMetrics(t *testing.T) *Metrics {
	t.Helper()
	m, err := NewMetricsOn(prometheus.NewRegistry(), "iam", "test")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return m
}

func TestNewMetricsOn_Success(t *testing.T) {
	m := testMetrics(t)
	ctx := context.Background()
	m.RecordWrite(ctx, "dept_role", "success")
	m.RecordResolutionCall(ctx, "success")
	m.RecordOffboardingCascade(ctx, "success")
	m.RecordUnknownEventAcknowledged("offboarding_consumer", "SomethingElse")
	m.RecordProcessedEventsDuplicate("offboarding_consumer")
	m.RecordCacheHit(CacheKeyMappings, true)
}

func TestNewMetrics_Idempotent(t *testing.T) {
	a, err := NewMetrics("iam", "test")
	if err != nil {
		t.Fatalf("first NewMetrics: %v", err)
	}
	b, err := NewMetrics("iam", "test")
	if err != nil {
		t.Fatalf("second NewMetrics: %v", err)
	}
	if a != b {
		t.Fatal("expected NewMetrics to return the same instance")
	}
}

func TestNewMetricsOn_CarriesGincommonConstLabels(t *testing.T) {
	_ = gincommon.ObservabilityMiddlewares(gincommon.Config{
		ServiceName:  "group-mapping-jit-config",
		BuildVersion: "test",
	})
	if len(gincommon.MetricsConstLabels()) == 0 {
		t.Fatal("expected gincommon {service, version} const labels after ObservabilityMiddlewares")
	}
	if _, err := NewMetricsOn(prometheus.NewRegistry(), "iam", "test"); err != nil {
		t.Fatalf("register with const labels: %v", err)
	}
}

func TestNewMetricsOn_DuplicateRegistration(t *testing.T) {
	reg := prometheus.NewRegistry()
	if _, err := NewMetricsOn(reg, "iam", "test"); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if _, err := NewMetricsOn(reg, "iam", "test"); err == nil {
		t.Fatal("expected duplicate registration error")
	}
}

func TestNewMetricsOn_PropagatesEachInstrumentError(t *testing.T) {
	// 12 instruments: 6 canonical (iam_group_mapping_*) + 6 legacy (group_mapping_*).
	for failOn := 1; failOn <= 12; failOn++ {
		_, err := NewMetricsOn(&failNthRegisterer{failOn: failOn}, "iam", "test")
		if err == nil {
			t.Fatalf("expected error when instrument %d registration fails", failOn)
		}
	}
}

func TestNewMetricsOn_NilSafeRecord(_ *testing.T) {
	var m *Metrics
	m.RecordWrite(context.Background(), "dept_role", "success")
	m.RecordResolutionCall(context.Background(), "success")
	m.RecordOffboardingCascade(context.Background(), "success")
	m.RecordUnknownEventAcknowledged("offboarding_consumer", "SomethingElse")
	m.RecordProcessedEventsDuplicate("offboarding_consumer")
	m.RecordCacheHit(CacheKeyMappings, true)

	empty := &Metrics{}
	empty.RecordWrite(context.Background(), "dept_role", "success")
	empty.RecordResolutionCall(context.Background(), "success")
	empty.RecordOffboardingCascade(context.Background(), "success")
	empty.RecordUnknownEventAcknowledged("offboarding_consumer", "SomethingElse")
	empty.RecordProcessedEventsDuplicate("offboarding_consumer")
	empty.RecordCacheHit(CacheKeyMappings, true)
}

func TestRecordCacheHit_UpdatesRatio(t *testing.T) {
	m := testMetrics(t)

	if got := gaugeValue(t, m.cacheHitRatio, CacheKeyDepartments); got != 0 {
		t.Fatalf("expected 0 for gm:departments with no hits/misses, got %v", got)
	}
	if got := gaugeValue(t, m.cacheHitRatio, CacheKeyMappings); got != 0 {
		t.Fatalf("expected 0 for gm:mappings with no hits/misses, got %v", got)
	}

	m.RecordCacheHit(CacheKeyMappings, true)
	m.RecordCacheHit(CacheKeyMappings, true)
	m.RecordCacheHit(CacheKeyMappings, false)
	m.RecordCacheHit(CacheKeyDepartments, true)
	m.RecordCacheHit("unknown-key", true) // silently ignored, no panic

	if got, want := gaugeValue(t, m.cacheHitRatio, CacheKeyMappings), 2.0/3.0; got != want {
		t.Fatalf("expected gm:mappings hit ratio %v, got %v", want, got)
	}
	if got, want := gaugeValue(t, m.cacheHitRatio, CacheKeyDepartments), 1.0; got != want {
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

// failNthRegisterer fails Register on the Nth call (1-indexed) so each of
// newMetrics' sequential error-propagation branches can be exercised.
type failNthRegisterer struct {
	n      int
	failOn int
}

func (r *failNthRegisterer) Register(prometheus.Collector) error {
	r.n++
	if r.n == r.failOn {
		return errors.New("register failed")
	}
	return nil
}

func (r *failNthRegisterer) MustRegister(...prometheus.Collector) {}

func (r *failNthRegisterer) Unregister(prometheus.Collector) bool { return false }

func gaugeValue(t *testing.T, g *prometheus.GaugeVec, key string) float64 {
	t.Helper()
	m, err := g.GetMetricWithLabelValues(key)
	if err != nil {
		t.Fatalf("get metric %q: %v", key, err)
	}
	var pb dto.Metric
	if err := m.Write(&pb); err != nil {
		t.Fatalf("write metric: %v", err)
	}
	return pb.GetGauge().GetValue()
}
