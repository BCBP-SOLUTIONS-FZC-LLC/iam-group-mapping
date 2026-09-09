// Package observability holds the Prometheus business-metrics instrumentation
// shared by every layer of this service (HTTP, service, cache, consumer),
// and the small set of slog field names used consistently across all log
// records for trace correlation.
package observability

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
)

// Structured logging field names, used consistently across every layer so
// log aggregation can correlate a single request or event end to end.
const (
	LogFieldTraceID   = "trace_id"
	LogFieldRequestID = "request_id"
	LogFieldTenantID  = "tenant_id"
	LogFieldUserID    = "user_id"
)

// Metrics holds every Prometheus instrument this service emits.
//
// Generic HTTP request metrics (count, duration) are NOT here — those are
// platform-gincommon's http_requests_total / http_request_duration_seconds,
// registered by gincommon.ObservabilityMiddlewares (see router.go). This
// type only holds business-level instruments gincommon has no API for.
type Metrics struct {
	writesTotal        *prometheus.CounterVec
	resolutionCalls    *prometheus.CounterVec
	offboardingCascade *prometheus.CounterVec
	cacheHitRatio      *prometheus.GaugeVec
	unknownEvents      *prometheus.CounterVec
	processedDupes     *prometheus.CounterVec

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

func gincommonLabels() prometheus.Labels {
	labels := gincommon.MetricsConstLabels()
	if len(labels) == 0 {
		return nil
	}
	return labels
}

var (
	registerOnce sync.Once
	live         *Metrics
	registerErr  error
)

// NewMetrics registers every group_mapping_* collector onto gincommon's
// Prometheus registerer (same registry and {service, version} const labels
// as HTTP metrics). Call once at startup AFTER ObservabilityMiddlewares
// has run and BEFORE the /metrics endpoint is served. Idempotent.
func NewMetrics() (*Metrics, error) {
	registerOnce.Do(func() {
		live, registerErr = newMetrics(gincommon.MetricsRegisterer())
	})
	return live, registerErr
}

// NewMetricsOn builds and registers every group_mapping_* instrument onto
// an isolated registerer. Tests that must not pollute the process-wide
// gincommon registry use this; the composition root calls NewMetrics().
func NewMetricsOn(reg prometheus.Registerer) (*Metrics, error) {
	return newMetrics(reg)
}

func newMetrics(reg prometheus.Registerer) (*Metrics, error) {
	labels := gincommonLabels()
	m := &Metrics{
		writesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_writes_total",
			Help:        "Total reconcile writes, by mapping type and result",
			ConstLabels: labels,
		}, []string{"mapping_type", "result"}),
		resolutionCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_resolution_calls_total",
			Help:        "Total JIT group-resolution calls (GM-I1), by result",
			ConstLabels: labels,
		}, []string{"result"}),
		offboardingCascade: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_tenant_offboarding_cascade_total",
			Help:        "Total tenant offboarding cascade deletions, by result",
			ConstLabels: labels,
		}, []string{"result"}),
		cacheHitRatio: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "group_mapping_cache_hit_ratio",
			Help:        "Ratio of cache hits to total lookups since process start, by key (gm:departments, gm:mappings)",
			ConstLabels: labels,
		}, []string{"key"}),
		unknownEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_unknown_event_acknowledged_total",
			Help:        "Inbound events silently acknowledged because no handler is wired for the type — sustained nonzero rate means a producer added a new type",
			ConstLabels: labels,
		}, []string{"consumer", "event_type"}),
		processedDupes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_processed_events_duplicates_total",
			Help:        "SQS redeliveries filtered by processed_events composite PK",
			ConstLabels: labels,
		}, []string{"consumer"}),
	}

	collectors := []prometheus.Collector{
		m.writesTotal,
		m.resolutionCalls,
		m.offboardingCascade,
		m.cacheHitRatio,
		m.unknownEvents,
		m.processedDupes,
	}
	for _, c := range collectors {
		if err := reg.Register(c); err != nil {
			return nil, err
		}
	}

	// Pre-initialize labels so dashboards show 0 rather than "no data".
	m.cacheHitRatio.WithLabelValues(CacheKeyDepartments).Set(0)
	m.cacheHitRatio.WithLabelValues(CacheKeyMappings).Set(0)

	return m, nil
}

// RecordWrite increments group_mapping_writes_total for a reconcile write
// against mappingType ("dept_role", "dept", "tenant_role"), tagged with
// result ("success" or "error").
func (m *Metrics) RecordWrite(_ context.Context, mappingType, result string) {
	if m == nil || m.writesTotal == nil {
		return
	}
	m.writesTotal.WithLabelValues(mappingType, result).Inc()
}

// RecordResolutionCall increments group_mapping_resolution_calls_total,
// tagged with result ("success" or "error").
func (m *Metrics) RecordResolutionCall(_ context.Context, result string) {
	if m == nil || m.resolutionCalls == nil {
		return
	}
	m.resolutionCalls.WithLabelValues(result).Inc()
}

// RecordOffboardingCascade increments
// group_mapping_tenant_offboarding_cascade_total, tagged with result
// ("success" or "error").
func (m *Metrics) RecordOffboardingCascade(_ context.Context, result string) {
	if m == nil || m.offboardingCascade == nil {
		return
	}
	m.offboardingCascade.WithLabelValues(result).Inc()
}

// RecordCacheHit feeds the group_mapping_cache_hit_ratio gauge for the
// named cache region (CacheKeyDepartments or CacheKeyMappings).
func (m *Metrics) RecordCacheHit(key string, hit bool) {
	if m == nil {
		return
	}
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
	if m.cacheHitRatio == nil {
		return
	}
	total := hits.Load() + misses.Load()
	ratio := 0.0
	if total > 0 {
		ratio = float64(hits.Load()) / float64(total)
	}
	m.cacheHitRatio.WithLabelValues(key).Set(ratio)
}

// RecordUnknownEventAcknowledged increments
// group_mapping_unknown_event_acknowledged_total for a silently-acked
// inbound type with no wired handler (iam-realm-provisioner /
// iam-org-membership forward-compat path).
func (m *Metrics) RecordUnknownEventAcknowledged(consumer, eventType string) {
	if m == nil || m.unknownEvents == nil {
		return
	}
	m.unknownEvents.WithLabelValues(consumer, eventType).Inc()
}

// RecordProcessedEventsDuplicate increments
// group_mapping_processed_events_duplicates_total when a redelivery is
// filtered by processed_events.
func (m *Metrics) RecordProcessedEventsDuplicate(consumer string) {
	if m == nil || m.processedDupes == nil {
		return
	}
	m.processedDupes.WithLabelValues(consumer).Inc()
}
