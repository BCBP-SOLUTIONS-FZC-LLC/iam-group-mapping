package observability

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
)

// TestMain initializes gincommon's metrics identity: gincommon.NewCounterVec
// refuses to build a collector before it.
func TestMain(m *testing.M) {
	InitForTest()
	os.Exit(m.Run())
}

func testMetrics(t *testing.T) *Metrics {
	t.Helper()
	m, err := NewMetricsOn(prometheus.NewRegistry())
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
	m.RecordCacheHit(CacheKeyMappings, true)
	m.RecordCatalogInvalidation("success")
}

func TestNewMetrics_Idempotent(t *testing.T) {
	a, err := NewMetrics()
	if err != nil {
		t.Fatalf("first NewMetrics: %v", err)
	}
	b, err := NewMetrics()
	if err != nil {
		t.Fatalf("second NewMetrics: %v", err)
	}
	if a != b {
		t.Fatal("expected NewMetrics to return the same instance")
	}
}

func TestNewMetricsOn_CarriesGincommonConstLabels(t *testing.T) {
	want := gincommon.MetricsConstLabels()
	if want[LabelDomain] != Domain || want[LabelEnvironment] != "test" || want["service"] != ServiceName {
		t.Fatalf("gincommon const labels after InitForTest = %v", want)
	}
	reg := prometheus.NewRegistry()
	if _, err := NewMetricsOn(reg); err != nil {
		t.Fatalf("register with const labels: %v", err)
	}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if !strings.HasPrefix(mf.GetName(), metricPrefix) {
			t.Errorf("%s: every business metric must carry the Tier 3 prefix %s", mf.GetName(), metricPrefix)
		}
		for _, series := range mf.GetMetric() {
			got := map[string]string{}
			for _, l := range series.GetLabel() {
				got[l.GetName()] = l.GetValue()
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: %s=%q, want %q", mf.GetName(), k, got[k], v)
				}
			}
			if _, ok := got["version"]; ok {
				t.Errorf("%s: version is only on platform_build_info", mf.GetName())
			}
		}
	}
}

func TestNewMetricsOn_DuplicateRegistration(t *testing.T) {
	reg := prometheus.NewRegistry()
	if _, err := NewMetricsOn(reg); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if _, err := NewMetricsOn(reg); err == nil {
		t.Fatal("expected duplicate registration error")
	}
}

func TestNewMetricsOn_PropagatesEachInstrumentError(t *testing.T) {
	// Instrument count — update this whenever newMetrics registers a new collector.
	// Current breakdown (17 total):
	//   counters (10): writes_total, resolution_calls_total,
	//     tenant_offboarding_cascade_total, cache_requests_total,
	//     cache_invalidation_failures_total, unknown_event_acknowledged_total,
	//     dead_lettered_messages_total, request_timeouts_total,
	//     catalog_invalidations_total, roles_invalidations_total (ADR-0009)
	//   gauges (2): cache_hit_ratio, db_up
	//   histograms (5): catalog_request_seconds, roles_catalog_request_seconds
	//     (ADR-0009), write_duration_seconds, resolution_duration_seconds,
	//     platform_dependency_request_seconds (Tier 1 shared, via NewSharedHistogramVec)
	// Total: 10 counters + 2 gauges + 5 histograms = 17
	// (Other platform_* metrics are from platform-events, platform-gincommon, platform-audit.)
	const instruments = 17
	for failOn := 1; failOn <= instruments; failOn++ {
		_, err := NewMetricsOn(&failNthRegisterer{failOn: failOn})
		if err == nil {
			t.Fatalf("expected error when instrument %d registration fails", failOn)
		}
	}
	if _, err := NewMetricsOn(&failNthRegisterer{failOn: instruments + 1}); err != nil {
		t.Fatalf("expected exactly %d instruments, got an error past them: %v", instruments, err)
	}
}

func TestNewMetricsOn_NilSafeRecord(_ *testing.T) {
	var m *Metrics
	m.RecordWrite(context.Background(), "dept_role", "success")
	m.RecordResolutionCall(context.Background(), "success")
	m.RecordOffboardingCascade(context.Background(), "success")
	m.RecordUnknownEventAcknowledged("offboarding_consumer", "SomethingElse")
	m.RecordCacheHit(CacheKeyMappings, true)
	m.RecordCacheInvalidationFailure()
	m.SetDBUp(true)
	m.InitDeadLetterSeries("q", "T")
	m.RecordMessageDeadLettered("q", "T", DLQReasonStalePurge)
	m.RecordCatalogInvalidation("success")
	m.RecordWriteDuration(context.Background(), "dept_role", "success", 0.1)
	m.RecordResolutionDuration(context.Background(), "success", 0.01)

	empty := &Metrics{}
	empty.RecordWrite(context.Background(), "dept_role", "success")
	empty.RecordResolutionCall(context.Background(), "success")
	empty.RecordOffboardingCascade(context.Background(), "success")
	empty.RecordUnknownEventAcknowledged("offboarding_consumer", "SomethingElse")
	empty.RecordCacheHit(CacheKeyMappings, true)
	empty.RecordCacheInvalidationFailure()
	empty.SetDBUp(true)
	empty.RecordWriteDuration(context.Background(), "dept_role", "success", 0.1)
	empty.RecordResolutionDuration(context.Background(), "success", 0.01)
	empty.InitDeadLetterSeries("q", "T")
	empty.RecordMessageDeadLettered("q", "T", DLQReasonStalePurge)
	empty.RecordCatalogInvalidation("success")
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

// TestRecordUnknownEventAcknowledged_BoundsEventTypeLabel verifies a
// producer sending many distinct types cannot mint unbounded series.
func TestRecordUnknownEventAcknowledged_BoundsEventTypeLabel(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewMetricsOn(reg)
	if err != nil {
		t.Fatalf("new metrics: %v", err)
	}
	for i := range 100 {
		m.RecordUnknownEventAcknowledged("offboarding_consumer", fmt.Sprintf("Type%d", i))
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != "iam_group_mapping_unknown_event_acknowledged_total" {
			continue
		}
		if got := len(f.GetMetric()); got != 21 {
			t.Fatalf("expected 20 tracked types + other = 21 series, got %d", got)
		}
		return
	}
	t.Fatal("metric not found")
}

func TestNewMetrics_PreinitializesOffboardingCascade(t *testing.T) {
	reg := prometheus.NewRegistry()
	if _, err := NewMetricsOn(reg); err != nil {
		t.Fatal(err)
	}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, mf := range mfs {
		if mf.GetName() != "iam_group_mapping_tenant_offboarding_cascade_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "result" {
					seen[l.GetValue()] = true
				}
			}
		}
	}
	if !seen["success"] || !seen["error"] {
		t.Fatalf("expected success and error series at 0, got %v", seen)
	}
}

// gatherValues flattens reg into "name{label=value,...}" -> value, labels
// in exposition (sorted) order. Const labels are left out: whether another
// test in this package initialized gincommon first must not matter.
func gatherValues(t *testing.T, reg *prometheus.Registry) map[string]float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			var labels []string
			for _, l := range m.GetLabel() {
				switch l.GetName() {
				case "service", "version", LabelDomain, LabelEnvironment:
					continue
				}
				labels = append(labels, l.GetName()+"="+l.GetValue())
			}
			key := mf.GetName() + "{" + strings.Join(labels, ",")
			key += "}"
			switch {
			case m.GetCounter() != nil:
				out[key] = m.GetCounter().GetValue()
			case m.GetGauge() != nil:
				out[key] = m.GetGauge().GetValue()
			}
		}
	}
	return out
}

// TestNoUnprefixedNames pins the end of the group_mapping_* names: every
// series this package emits is Tier 3 (iam_group_mapping_*). Before the
// standard the same metrics were also emitted as group_mapping_*; gincommon
// now refuses a name without the service prefix.
func TestNoUnprefixedNames(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m.RecordWrite(ctx, "dept", "success")
	m.RecordResolutionCall(ctx, "error")
	m.RecordOffboardingCascade(ctx, "success")
	m.RecordCacheHit(CacheKeyMappings, false)
	m.RecordUnknownEventAcknowledged("offboarding_consumer", "Other")
	m.RecordCacheInvalidationFailure()
	m.RecordCatalogInvalidation("success")
	m.RecordCatalogRequest(0.05, true)
	m.SetDBUp(true)
	m.RecordMessageDeadLettered("q", "T", DLQReasonRetriesExhausted)

	got := gatherValues(t, reg)
	if len(got) == 0 {
		t.Fatal("no series gathered")
	}
	for key := range got {
		if !strings.HasPrefix(key, metricPrefix) {
			t.Errorf("%s is not a Tier 3 %s* name", key, metricPrefix)
		}
	}
}

func TestDeadLetterMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.InitDeadLetterSeries("q", "T")
	got := gatherValues(t, reg)
	for _, reason := range DLQReasons {
		name := "iam_group_mapping_dead_lettered_messages_total{event_type=T,queue=q,reason=" + reason + "}"
		if g, ok := got[name]; !ok || g != 0 {
			t.Errorf("after InitDeadLetterSeries %s = %v (present %v), want 0", name, g, ok)
		}
	}

	m.RecordMessageDeadLettered("q", "T", DLQReasonRetriesExhausted)
	got = gatherValues(t, reg)
	for name, v := range map[string]float64{
		"iam_group_mapping_dead_lettered_messages_total{event_type=T,queue=q,reason=retries_exhausted}": 1,
		"iam_group_mapping_dead_lettered_messages_total{event_type=T,queue=q,reason=schema_violation}":  0,
	} {
		if got[name] != v {
			t.Errorf("%s = %v, want %v", name, got[name], v)
		}
	}
}

func TestNormalizeEnvironment(t *testing.T) {
	for in, want := range map[string]string{
		"dev": "dev", "development": "dev", "local": "dev",
		"test": "test", "staging": "staging",
		"production": "prod", "prod": "prod",
		"": "unknown", "qa": "unknown",
	} {
		if got := NormalizeEnvironment(in); got != want {
			t.Errorf("NormalizeEnvironment(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRecordCatalogRequest_ObservesHistogram(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.RecordCatalogRequest(0.042, true)
	m.RecordCatalogRequest(0.500, false)

	mfs, gatherErr := reg.Gather()
	if gatherErr != nil {
		t.Fatal(gatherErr)
	}
	counts := map[string]uint64{}
	for _, mf := range mfs {
		if mf.GetName() != "iam_group_mapping_catalog_request_seconds" {
			continue
		}
		for _, series := range mf.GetMetric() {
			for _, l := range series.GetLabel() {
				if l.GetName() == "outcome" {
					counts[l.GetValue()] = series.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	if counts["success"] != 1 {
		t.Errorf("success sample count = %d, want 1", counts["success"])
	}
	if counts["error"] != 1 {
		t.Errorf("error sample count = %d, want 1", counts["error"])
	}
}

func TestRecordCatalogRequest_NilSafe(_ *testing.T) {
	var m *Metrics
	m.RecordCatalogRequest(0.1, true) // must not panic
}

// TestRecordCatalogRequest_CoEmitsPlatformDependencyMetric verifies that
// RecordCatalogRequest and RecordRolesCatalogRequest also observe
// platform_dependency_request_seconds with the correct label values
// (backward-compat migration Phase 1: both old and new emitted in parallel).
func TestRecordCatalogRequest_CoEmitsPlatformDependencyMetric(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}

	m.RecordCatalogRequest(0.042, true)
	m.RecordCatalogRequest(0.500, false)
	m.RecordRolesCatalogRequest(0.030, true)

	mfs, gatherErr := reg.Gather()
	if gatherErr != nil {
		t.Fatal(gatherErr)
	}

	type key struct{ dependency, operation, outcome string }
	counts := map[key]uint64{}
	for _, mf := range mfs {
		if mf.GetName() != "platform_dependency_request_seconds" {
			continue
		}
		for _, series := range mf.GetMetric() {
			labels := map[string]string{}
			for _, l := range series.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			k := key{labels["dependency"], labels["operation"], labels["outcome"]}
			counts[k] = series.GetHistogram().GetSampleCount()
		}
	}

	want := map[key]uint64{
		{DependencyCatalogDepartments, OperationGetDepartments, "success"}: 1,
		{DependencyCatalogDepartments, OperationGetDepartments, "error"}:   1,
		{DependencyCatalogRoles, OperationGetRoles, "success"}:             1,
	}
	for k, wantCount := range want {
		if got := counts[k]; got != wantCount {
			t.Errorf("platform_dependency_request_seconds{dependency=%s,operation=%s,outcome=%s} sample count = %d, want %d",
				k.dependency, k.operation, k.outcome, got, wantCount)
		}
	}
}
