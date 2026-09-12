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
//
// Canonical metric names follow the Enterprise Platform Observability Standard
// Tier-3 pattern: iam_group_mapping_<metric>. Legacy group_mapping_* names
// are emitted in parallel during the backward-compat migration period and
// will be removed after dashboards, alerts, SLOs, and HPA rules are fully
// migrated to the canonical names.
type Metrics struct {
	// Tier-3 canonical instruments: iam_group_mapping_*
	writesTotal        *prometheus.CounterVec
	resolutionCalls    *prometheus.CounterVec
	offboardingCascade *prometheus.CounterVec
	cacheHitRatio      *prometheus.GaugeVec
	unknownEvents      *prometheus.CounterVec
	processedDupes     *prometheus.CounterVec

	// Legacy instruments (deprecated): group_mapping_*
	// Emitted in parallel with the canonical names. Remove after the approved
	// sunset — once every dashboard, alert rule, SLO, and HPA reference has
	// been migrated to the iam_group_mapping_* canonical names above.
	legacyWritesTotal        *prometheus.CounterVec
	legacyResolutionCalls    *prometheus.CounterVec
	legacyOffboardingCascade *prometheus.CounterVec
	legacyCacheHitRatio      *prometheus.GaugeVec
	legacyUnknownEvents      *prometheus.CounterVec
	legacyProcessedDupes     *prometheus.CounterVec

	// Cache hit/miss accumulators. Shared by both canonical and legacy gauges
	// so a single atomic update drives both time series consistently.
	departmentsCacheHits   atomic.Int64
	departmentsCacheMisses atomic.Int64
	mappingsCacheHits      atomic.Int64
	mappingsCacheMisses    atomic.Int64
}

// Cache key labels reported on iam_group_mapping_cache_hit_ratio (and its
// legacy alias group_mapping_cache_hit_ratio) via RecordCacheHit.
const (
	CacheKeyDepartments = "gm:departments"
	CacheKeyMappings    = "gm:mappings"
)

// buildConstLabels merges the platform-gincommon {service, version} const
// labels with the required taxonomy labels {domain, environment}. The result
// is used as ConstLabels on every instrument so callers cannot omit them.
func buildConstLabels(domain, environment string) prometheus.Labels {
	merged := prometheus.Labels{
		"domain":      domain,
		"environment": environment,
	}
	for k, v := range gincommon.MetricsConstLabels() {
		merged[k] = v
	}
	return merged
}

var (
	registerOnce sync.Once
	live         *Metrics
	registerErr  error
)

// NewMetrics registers every iam_group_mapping_* (and legacy group_mapping_*)
// collector onto gincommon's Prometheus registerer (same registry and const
// labels as HTTP metrics). domain is the platform taxonomy domain label
// ("iam"); environment is the deployment environment label (e.g., "production").
// Call once at startup AFTER ObservabilityMiddlewares has run and BEFORE the
// /metrics endpoint is served. Idempotent.
func NewMetrics(domain, environment string) (*Metrics, error) {
	registerOnce.Do(func() {
		live, registerErr = newMetrics(gincommon.MetricsRegisterer(), domain, environment)
	})
	return live, registerErr
}

// NewMetricsOn builds and registers every instrument onto an isolated
// registerer. Tests that must not pollute the process-wide gincommon registry
// use this; the composition root calls NewMetrics().
func NewMetricsOn(reg prometheus.Registerer, domain, environment string) (*Metrics, error) {
	return newMetrics(reg, domain, environment)
}

func newMetrics(reg prometheus.Registerer, domain, environment string) (*Metrics, error) {
	labels := buildConstLabels(domain, environment)

	m := &Metrics{
		// Tier-3 canonical: iam_group_mapping_*
		writesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "iam_group_mapping_writes_total",
			Help:        "Total reconcile writes by mapping type and result (Tier-3: iam_group_mapping)",
			ConstLabels: labels,
		}, []string{"mapping_type", "result"}),
		resolutionCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "iam_group_mapping_resolution_calls_total",
			Help:        "Total JIT group-resolution calls (GM-I1) by result (Tier-3: iam_group_mapping)",
			ConstLabels: labels,
		}, []string{"result"}),
		offboardingCascade: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "iam_group_mapping_tenant_offboarding_cascade_total",
			Help:        "Total tenant offboarding cascade deletions by result (Tier-3: iam_group_mapping)",
			ConstLabels: labels,
		}, []string{"result"}),
		cacheHitRatio: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "iam_group_mapping_cache_hit_ratio",
			Help:        "Ratio of cache hits to total lookups since process start by key (gm:departments, gm:mappings) (Tier-3: iam_group_mapping)",
			ConstLabels: labels,
		}, []string{"key"}),
		unknownEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "iam_group_mapping_unknown_event_acknowledged_total",
			Help:        "Inbound events silently acknowledged because no handler is wired for the type — sustained nonzero rate means a producer added a new type (Tier-3: iam_group_mapping)",
			ConstLabels: labels,
		}, []string{"consumer", "event_type"}),
		processedDupes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "iam_group_mapping_processed_events_duplicates_total",
			Help:        "SQS redeliveries filtered by processed_events composite PK (Tier-3: iam_group_mapping)",
			ConstLabels: labels,
		}, []string{"consumer"}),

		// Legacy: group_mapping_* — deprecated, emitted in parallel.
		// Remove after migration sunset (dashboards, alerts, SLOs, HPA migrated).
		legacyWritesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_writes_total",
			Help:        "DEPRECATED: use iam_group_mapping_writes_total. Will be removed after observability migration sunset.",
			ConstLabels: labels,
		}, []string{"mapping_type", "result"}),
		legacyResolutionCalls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_resolution_calls_total",
			Help:        "DEPRECATED: use iam_group_mapping_resolution_calls_total. Will be removed after observability migration sunset.",
			ConstLabels: labels,
		}, []string{"result"}),
		legacyOffboardingCascade: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_tenant_offboarding_cascade_total",
			Help:        "DEPRECATED: use iam_group_mapping_tenant_offboarding_cascade_total. Will be removed after observability migration sunset.",
			ConstLabels: labels,
		}, []string{"result"}),
		legacyCacheHitRatio: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "group_mapping_cache_hit_ratio",
			Help:        "DEPRECATED: use iam_group_mapping_cache_hit_ratio. Will be removed after observability migration sunset.",
			ConstLabels: labels,
		}, []string{"key"}),
		legacyUnknownEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_unknown_event_acknowledged_total",
			Help:        "DEPRECATED: use iam_group_mapping_unknown_event_acknowledged_total. Will be removed after observability migration sunset.",
			ConstLabels: labels,
		}, []string{"consumer", "event_type"}),
		legacyProcessedDupes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "group_mapping_processed_events_duplicates_total",
			Help:        "DEPRECATED: use iam_group_mapping_processed_events_duplicates_total. Will be removed after observability migration sunset.",
			ConstLabels: labels,
		}, []string{"consumer"}),
	}

	collectors := []prometheus.Collector{
		// Canonical first so any registration error surfaces with a canonical name.
		m.writesTotal,
		m.resolutionCalls,
		m.offboardingCascade,
		m.cacheHitRatio,
		m.unknownEvents,
		m.processedDupes,
		// Legacy (deprecated) — parallel emit for backward compat.
		m.legacyWritesTotal,
		m.legacyResolutionCalls,
		m.legacyOffboardingCascade,
		m.legacyCacheHitRatio,
		m.legacyUnknownEvents,
		m.legacyProcessedDupes,
	}
	for _, c := range collectors {
		if err := reg.Register(c); err != nil {
			return nil, err
		}
	}

	// Pre-initialize labels so dashboards show 0 rather than "no data".
	m.cacheHitRatio.WithLabelValues(CacheKeyDepartments).Set(0)
	m.cacheHitRatio.WithLabelValues(CacheKeyMappings).Set(0)
	m.legacyCacheHitRatio.WithLabelValues(CacheKeyDepartments).Set(0)
	m.legacyCacheHitRatio.WithLabelValues(CacheKeyMappings).Set(0)

	return m, nil
}

// RecordWrite increments iam_group_mapping_writes_total (and its legacy alias)
// for a reconcile write against mappingType ("dept_role", "dept",
// "tenant_role"), tagged with result ("success" or "error").
func (m *Metrics) RecordWrite(_ context.Context, mappingType, result string) {
	if m == nil {
		return
	}
	if m.writesTotal != nil {
		m.writesTotal.WithLabelValues(mappingType, result).Inc()
	}
	if m.legacyWritesTotal != nil {
		m.legacyWritesTotal.WithLabelValues(mappingType, result).Inc()
	}
}

// RecordResolutionCall increments iam_group_mapping_resolution_calls_total
// (and its legacy alias), tagged with result ("success" or "error").
func (m *Metrics) RecordResolutionCall(_ context.Context, result string) {
	if m == nil {
		return
	}
	if m.resolutionCalls != nil {
		m.resolutionCalls.WithLabelValues(result).Inc()
	}
	if m.legacyResolutionCalls != nil {
		m.legacyResolutionCalls.WithLabelValues(result).Inc()
	}
}

// RecordOffboardingCascade increments
// iam_group_mapping_tenant_offboarding_cascade_total (and its legacy alias),
// tagged with result ("success" or "error").
func (m *Metrics) RecordOffboardingCascade(_ context.Context, result string) {
	if m == nil {
		return
	}
	if m.offboardingCascade != nil {
		m.offboardingCascade.WithLabelValues(result).Inc()
	}
	if m.legacyOffboardingCascade != nil {
		m.legacyOffboardingCascade.WithLabelValues(result).Inc()
	}
}

// RecordCacheHit feeds iam_group_mapping_cache_hit_ratio (and its legacy
// alias) for the named cache region (CacheKeyDepartments or CacheKeyMappings).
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
	total := hits.Load() + misses.Load()
	ratio := 0.0
	if total > 0 {
		ratio = float64(hits.Load()) / float64(total)
	}
	if m.cacheHitRatio != nil {
		m.cacheHitRatio.WithLabelValues(key).Set(ratio)
	}
	if m.legacyCacheHitRatio != nil {
		m.legacyCacheHitRatio.WithLabelValues(key).Set(ratio)
	}
}

// RecordUnknownEventAcknowledged increments
// iam_group_mapping_unknown_event_acknowledged_total (and its legacy alias)
// for a silently-acked inbound type with no wired handler.
func (m *Metrics) RecordUnknownEventAcknowledged(consumer, eventType string) {
	if m == nil {
		return
	}
	if m.unknownEvents != nil {
		m.unknownEvents.WithLabelValues(consumer, eventType).Inc()
	}
	if m.legacyUnknownEvents != nil {
		m.legacyUnknownEvents.WithLabelValues(consumer, eventType).Inc()
	}
}

// RecordProcessedEventsDuplicate increments
// iam_group_mapping_processed_events_duplicates_total (and its legacy alias)
// when a redelivery is filtered by processed_events.
func (m *Metrics) RecordProcessedEventsDuplicate(consumer string) {
	if m == nil {
		return
	}
	if m.processedDupes != nil {
		m.processedDupes.WithLabelValues(consumer).Inc()
	}
	if m.legacyProcessedDupes != nil {
		m.legacyProcessedDupes.WithLabelValues(consumer).Inc()
	}
}
