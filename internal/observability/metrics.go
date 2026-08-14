// Package observability holds the OpenTelemetry metrics instrumentation
// shared by every layer of this service (HTTP, service, cache, consumer),
// and the small set of slog field names used consistently across all log
// records for trace correlation.
package observability

import (
	"context"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Structured logging field names, used consistently across every layer so
// log aggregation can correlate a single request or event end to end.
const (
	LogFieldTraceID   = "trace_id"
	LogFieldRequestID = "request_id"
	LogFieldTenantID  = "tenant_id"
	LogFieldUserID    = "user_id"
)

// Metrics holds every OpenTelemetry instrument this service emits.
type Metrics struct {
	requestsTotal      metric.Int64Counter
	requestDuration    metric.Float64Histogram
	writesTotal        metric.Int64Counter
	resolutionCalls    metric.Int64Counter
	offboardingCascade metric.Int64Counter

	// Two cache regions this service owns (LLD §6/§11.2): gm:departments
	// (GM-4 write-time validity checks) and gm:mappings:{tenant}:local
	// (GM-1/GM-3/GM-6 admin reads — never GM-I1, see GM-D3).
	departmentsCacheHits   atomic.Int64
	departmentsCacheMisses atomic.Int64
	mappingsCacheHits      atomic.Int64
	mappingsCacheMisses    atomic.Int64
}

// Cache key labels reported on the group_mapping_cache_hit_ratio gauge.
const (
	CacheKeyDepartments = "gm:departments"
	CacheKeyMappings    = "gm:mappings"
)

// NewMetrics registers every group_mapping_* instrument against meter.
func NewMetrics(meter metric.Meter) (*Metrics, error) {
	requestsTotal, err := meter.Int64Counter(
		"group_mapping_requests_total",
		metric.WithDescription("Total HTTP requests handled, by method/path/status"),
	)
	if err != nil {
		return nil, err
	}

	requestDuration, err := meter.Float64Histogram(
		"group_mapping_request_duration_seconds",
		metric.WithDescription("HTTP request duration in seconds, by method/path"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}

	writesTotal, err := meter.Int64Counter(
		"group_mapping_writes_total",
		metric.WithDescription("Total reconcile writes, by mapping type and result"),
	)
	if err != nil {
		return nil, err
	}

	resolutionCalls, err := meter.Int64Counter(
		"group_mapping_resolution_calls_total",
		metric.WithDescription("Total JIT group-resolution calls (GM-I1), by result"),
	)
	if err != nil {
		return nil, err
	}

	offboardingCascade, err := meter.Int64Counter(
		"group_mapping_tenant_offboarding_cascade_total",
		metric.WithDescription("Total tenant offboarding cascade deletions, by result"),
	)
	if err != nil {
		return nil, err
	}

	m := &Metrics{
		requestsTotal:      requestsTotal,
		requestDuration:    requestDuration,
		writesTotal:        writesTotal,
		resolutionCalls:    resolutionCalls,
		offboardingCascade: offboardingCascade,
	}

	if _, err := meter.Float64ObservableGauge(
		"group_mapping_cache_hit_ratio",
		metric.WithDescription("Ratio of cache hits to total lookups since process start, by key (gm:departments, gm:mappings)"),
		metric.WithFloat64Callback(m.observeCacheHitRatio),
	); err != nil {
		return nil, err
	}

	return m, nil
}

func (m *Metrics) observeCacheHitRatio(_ context.Context, o metric.Float64Observer) error {
	observeRatio(o, CacheKeyDepartments, m.departmentsCacheHits.Load(), m.departmentsCacheMisses.Load())
	observeRatio(o, CacheKeyMappings, m.mappingsCacheHits.Load(), m.mappingsCacheMisses.Load())
	return nil
}

func observeRatio(o metric.Float64Observer, key string, hits, misses int64) {
	total := hits + misses
	ratio := 0.0
	if total > 0 {
		ratio = float64(hits) / float64(total)
	}
	o.Observe(ratio, metric.WithAttributes(attribute.String("key", key)))
}

// RecordRequest increments group_mapping_requests_total.
func (m *Metrics) RecordRequest(ctx context.Context, method, route string, status int) {
	m.requestsTotal.Add(ctx, 1, metric.WithAttributes(
		attribute.String("method", method),
		attribute.String("path", route),
		attribute.Int("status", status),
	))
}

// RecordRequestDuration records one observation of
// group_mapping_request_duration_seconds.
func (m *Metrics) RecordRequestDuration(ctx context.Context, method, route string, seconds float64) {
	m.requestDuration.Record(ctx, seconds, metric.WithAttributes(
		attribute.String("method", method),
		attribute.String("path", route),
	))
}

// RecordWrite increments group_mapping_writes_total for a reconcile write
// against mappingType ("dept_role", "dept", "tenant_role"), tagged with
// result ("success" or "error").
func (m *Metrics) RecordWrite(ctx context.Context, mappingType, result string) {
	m.writesTotal.Add(ctx, 1, metric.WithAttributes(
		attribute.String("mapping_type", mappingType),
		attribute.String("result", result),
	))
}

// RecordResolutionCall increments group_mapping_resolution_calls_total,
// tagged with result ("success" or "error").
func (m *Metrics) RecordResolutionCall(ctx context.Context, result string) {
	m.resolutionCalls.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

// RecordOffboardingCascade increments
// group_mapping_tenant_offboarding_cascade_total, tagged with result
// ("success" or "error").
func (m *Metrics) RecordOffboardingCascade(ctx context.Context, result string) {
	m.offboardingCascade.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
}

// RecordCacheHit feeds the group_mapping_cache_hit_ratio observable gauge
// for the named cache region (CacheKeyDepartments or CacheKeyMappings).
func (m *Metrics) RecordCacheHit(key string, hit bool) {
	var hits, misses *atomic.Int64
	switch key {
	case CacheKeyDepartments:
		hits, misses = &m.departmentsCacheHits, &m.departmentsCacheMisses
	case CacheKeyMappings:
		hits, misses = &m.mappingsCacheHits, &m.mappingsCacheMisses
	default:
		return
	}
	if hit {
		hits.Add(1)
	} else {
		misses.Add(1)
	}
}
