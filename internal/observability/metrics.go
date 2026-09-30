// Package observability holds the Prometheus business-metrics instrumentation
// shared by every layer of this service (HTTP, service, cache, consumer),
// and the small set of slog field names used consistently across all log
// records for trace correlation.
package observability

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"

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
	writesTotal        *gincommon.CounterVec
	resolutionCalls    *gincommon.CounterVec
	offboardingCascade *gincommon.CounterVec
	cacheHitRatio      *gincommon.GaugeVec
	cacheRequests      *gincommon.CounterVec
	unknownEvents      *gincommon.CounterVec
	invalidationFails  gincommon.Counter
	dbUp               gincommon.Gauge

	// Two cache regions this service owns (LLD §6/§11.2): gm:departments
	// (GM-4 write-time validity checks) and gm:mappings:{tenant}:local
	// (GM-1/GM-3/GM-6 admin reads — never GM-I1, see GM-D3).
	departmentsCacheHits   atomic.Int64
	departmentsCacheMisses atomic.Int64
	mappingsCacheHits      atomic.Int64
	mappingsCacheMisses    atomic.Int64

	// unknownEventTypes bounds the event_type label of
	// group_mapping_unknown_event_acknowledged_total: its values come from
	// whatever an upstream producer sends, so without a cap one misbehaving
	// producer could mint an unbounded number of series.
	unknownEventTypesMu sync.Mutex
	unknownEventTypes   map[string]struct{}
}

// maxUnknownEventTypes is how many distinct event_type label values
// group_mapping_unknown_event_acknowledged_total tracks per process; any
// further type is counted under unknownEventTypeOther.
const (
	maxUnknownEventTypes  = 20
	unknownEventTypeOther = "other"
)

// Cache key labels reported on the group_mapping_cache_hit_ratio gauge.
const (
	CacheKeyDepartments = "gm:departments"
	CacheKeyMappings    = "gm:mappings"
)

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
func NewMetricsOn(reg gincommon.Registerer) (*Metrics, error) {
	return newMetrics(reg)
}

func newMetrics(reg gincommon.Registerer) (*Metrics, error) {
	// Every collector is built and registered by platform-gincommon, with
	// its {service, version} const labels — this service never constructs
	// a Prometheus collector itself.
	m := &Metrics{}
	var err error
	counterVec := func(dst **gincommon.CounterVec, name, help string, labels ...string) {
		if err == nil {
			*dst, err = gincommon.NewCounterVec(reg, name, help, labels...)
		}
	}
	counterVec(&m.writesTotal, "group_mapping_writes_total",
		"Total reconcile writes, by mapping type and result", "mapping_type", "result")
	counterVec(&m.resolutionCalls, "group_mapping_resolution_calls_total",
		"Total JIT group-resolution calls (GM-I1), by result", "result")
	counterVec(&m.offboardingCascade, "group_mapping_tenant_offboarding_cascade_total",
		"Total tenant offboarding cascade deletions, by result", "result")
	counterVec(&m.cacheRequests, "group_mapping_cache_requests_total",
		"Cache lookups by key (gm:departments, gm:mappings) and result (hit, miss) — rate() this for a windowed hit ratio with a traffic guard", "key", "result")
	counterVec(&m.unknownEvents, "group_mapping_unknown_event_acknowledged_total",
		"Inbound events silently acknowledged because no handler is wired for the type — sustained nonzero rate means a producer added a new type", "consumer", "event_type")
	if err == nil {
		m.cacheHitRatio, err = gincommon.NewGaugeVec(reg, "group_mapping_cache_hit_ratio",
			"Ratio of cache hits to total lookups since process start, by key (gm:departments, gm:mappings)", "key")
	}
	if err == nil {
		m.invalidationFails, err = gincommon.NewCounter(reg, "group_mapping_cache_invalidation_failures_total",
			"Post-commit gm:mappings invalidations that failed after retry — admin reads for that tenant may be stale for up to the 120s TTL")
	}
	if err == nil {
		m.dbUp, err = gincommon.NewGauge(reg, "group_mapping_db_up",
			"1 if the last real Postgres readiness ping succeeded, 0 if it failed")
	}
	if err != nil {
		return nil, err
	}

	// The offboarding cascade counters ARE pre-initialized at 0: purges are
	// rare and spread across replicas, so a pod's first error would
	// otherwise be the series' first sample, already 1, which increase()
	// and rate() read as no change — GroupMappingOffboardingCascadeFailing
	// (the GDPR-path page) and SLO-3 would miss it.
	m.offboardingCascade.WithLabelValues("success")
	m.offboardingCascade.WithLabelValues("error")

	// The ratio gauge is deliberately NOT pre-initialized: a pod that has
	// served no GM-1/3/6 or GM-4 traffic has no ratio, and a synthetic 0
	// made the low-hit-ratio alert fire on idle pods.

	return m, nil
}

// RecordWrite increments group_mapping_writes_total for a reconcile write
// against mappingType ("dept_role", "dept", "tenant_role"), tagged with
// result: "success", "rejected" (a 4xx outcome — validation, forbidden,
// conflict), "canceled" (the client went away first — not a server
// failure, excluded from error-rate alerts), or "error" (a server-side
// failure).
func (m *Metrics) RecordWrite(_ context.Context, mappingType, result string) {
	if m == nil || m.writesTotal == nil {
		return
	}
	m.writesTotal.WithLabelValues(mappingType, result).Inc()
}

// RecordResolutionCall increments group_mapping_resolution_calls_total,
// tagged with result ("success", "canceled" or "error").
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
	result := "miss"
	if hit {
		hits.Add(1)
		result = "hit"
	} else {
		misses.Add(1)
	}
	if m.cacheRequests != nil {
		m.cacheRequests.WithLabelValues(key, result).Inc()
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
	m.unknownEvents.WithLabelValues(consumer, m.boundedEventType(eventType)).Inc()
}

// boundedEventType returns eventType if it is already tracked or there is
// room to track it (and it is a plausible type name), else
// unknownEventTypeOther.
func (m *Metrics) boundedEventType(eventType string) string {
	if eventType == "" || len(eventType) > 64 {
		return unknownEventTypeOther
	}
	m.unknownEventTypesMu.Lock()
	defer m.unknownEventTypesMu.Unlock()
	if _, ok := m.unknownEventTypes[eventType]; ok {
		return eventType
	}
	if len(m.unknownEventTypes) >= maxUnknownEventTypes {
		return unknownEventTypeOther
	}
	if m.unknownEventTypes == nil {
		m.unknownEventTypes = make(map[string]struct{}, maxUnknownEventTypes)
	}
	m.unknownEventTypes[eventType] = struct{}{}
	return eventType
}

// RecordCacheInvalidationFailure increments
// group_mapping_cache_invalidation_failures_total.
func (m *Metrics) RecordCacheInvalidationFailure() {
	if m == nil || m.invalidationFails == nil {
		return
	}
	m.invalidationFails.Inc()
}

// SetDBUp sets group_mapping_db_up from the latest readiness check.
func (m *Metrics) SetDBUp(up bool) {
	if m == nil || m.dbUp == nil {
		return
	}
	v := 0.0
	if up {
		v = 1
	}
	m.dbUp.Set(v)
}

// MetricsHandler serves gincommon's registry (gincommon.MetricsRegisterer):
// gincommon's http_* metrics plus every collector this service,
// platform-events and platform-pgcommon registered there.
func MetricsHandler() http.Handler { return gincommon.MetricsHandler() }
