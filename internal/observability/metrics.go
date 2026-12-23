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

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
)

// Structured logging field names, used consistently across every layer so
// log aggregation can correlate a single request or event end to end.
const (
	LogFieldTraceID   = "trace_id"
	LogFieldRequestID = "request_id"
	LogFieldTenantID  = "tenant_id"
	LogFieldUserID    = "user_id"
)

// Metric taxonomy (Enterprise Platform Observability Standard; the contract
// is deploy/monitoring/metrics-inventory.yaml, validated in CI against the
// registry mirror deploy/monitoring/metrics-registry.yaml):
//
//   - Tier 1, platform_*: normally emitted only by the libraries, but this
//     package co-registers platform_dependency_request_seconds via
//     gincommon.NewSharedHistogramVec (registry status: proposed, pending
//     governance ratification). It is emitted in parallel with the two
//     Tier 3 catalog latency histograms as Phase 1 of the backward-compat
//     migration documented in metrics-inventory.yaml migration_candidate
//     fields. gincommon refuses platform_* names from gincommon.NewCounterVec;
//     NewSharedHistogramVec is the approved path for shared registry metrics.
//   - Tier 2, iam_*: none. No approved IAM domain metric has this service's
//     semantics, and services do not invent domain metrics.
//   - Tier 3, iam_group_mapping_*: everything this package emits via the
//     counterVec/gaugeVec/histogramVec closures. The prefix is derived by
//     gincommon from Domain and ServiceName.
//
// Every collector carries the required {domain, service, environment}
// labels, injected centrally by gincommon (Config.Domain/Environment) and by
// the libraries' own identities. Instrumentation code never sets them.

// Domain is this service's value for the required domain label.
const Domain = "iam"

// ServiceName is the service label, OTel service.name and log service name
// (APP_NAME overrides it). gincommon derives the Tier 3 prefix
// iam_group_mapping_ from Domain and ServiceName, so it must stay
// group-mapping (or iam-group-mapping) for this package's names to register.
const ServiceName = "group-mapping"

// Names of the required labels injected centrally on every series.
const (
	LabelDomain      = "domain"
	LabelEnvironment = "environment"
)

// NormalizeEnvironment maps an ENVIRONMENT value onto the registry's
// environment vocabulary: dev, test, staging, prod. ENVIRONMENT is
// validated at startup, so "unknown" only shows up for a caller that skipped
// that validation (and gincommon then refuses to start).
func NormalizeEnvironment(environment string) string {
	switch environment {
	case "dev", "development", "local":
		return "dev"
	case "test":
		return "test"
	case "staging":
		return "staging"
	case "production", "prod":
		return "prod"
	default:
		return "unknown"
	}
}

var (
	metricsEnvOnce sync.Once
	metricsEnv     string
)

// MetricsEnvironment returns the environment of this process's metrics
// identity: the first value it is called with, normalized, for the life of
// the process. gincommon refuses a second identity with a different
// environment, so every gincommon.Config this service builds (the
// composition root's, each router engine's, InitForTest's) takes its
// Environment from here. The composition root calls it first, so the router
// engines repeat that identity. A test building routers with a different
// DocsConfig.Environment does not re-identify the process.
func MetricsEnvironment(environment string) string {
	metricsEnvOnce.Do(func() { metricsEnv = NormalizeEnvironment(environment) })
	return metricsEnv
}

// TestBuildVersion is the version InitForTest identifies the process with.
// A test that also builds a router (NewRouter calls ObservabilityMiddlewares
// again) must pass this version, or gincommon panics on the mismatch.
const TestBuildVersion = "test"

// InitForTest initializes gincommon's process-wide metrics identity (domain
// iam, environment test, version TestBuildVersion) if nothing has yet:
// gincommon.NewCounterVec refuses to build a collector before it. Tests that
// call NewMetricsOn use it; run() initializes the identity through
// setupTelemetry instead. The first initialization in a process wins. The
// version is explicit because an empty one makes gincommon read
// BUILD_VERSION, which the Makefile exports from git describe.
func InitForTest() {
	_ = gincommon.ObservabilityMiddlewares(gincommon.Config{
		ServiceName:  ServiceName,
		BuildVersion: TestBuildVersion,
		Domain:       Domain,
		Environment:  MetricsEnvironment("test"),
	})
}

// Metrics holds every Prometheus instrument this service emits itself.
//
// Generic HTTP request metrics (count, duration) are NOT here — those are
// platform-gincommon's platform_http_requests_total /
// platform_http_request_duration_seconds, registered by
// gincommon.ObservabilityMiddlewares (see router.go). The consumer's Tier 1
// message metrics are platform-events'. This type only holds instruments no
// library has an API for.
type Metrics struct {
	writesTotal           *gincommon.CounterVec
	resolutionCalls       *gincommon.CounterVec
	offboardingCascade    *gincommon.CounterVec
	cacheHitRatio         *gincommon.GaugeVec
	cacheRequests         *gincommon.CounterVec
	unknownEvents         *gincommon.CounterVec
	invalidationFails     *gincommon.CounterVec
	catalogInvalidations  *gincommon.CounterVec
	dbUp                  *gincommon.GaugeVec
	deadLetters           *gincommon.CounterVec
	requestTimeouts       *gincommon.CounterVec
	catalogRequestSeconds *gincommon.HistogramVec

	// Three cache regions this service owns (LLD §6/§11.2):
	//   gm:departments  — GM-4 write-time department validation.
	//   gm:mappings     — GM-1/GM-3/GM-6 admin reads (never GM-I1, GM-D3).
	//   gm:roles        — GM-5 write-time role validation (ADR-0009).
	departmentsCacheHits   atomic.Int64
	departmentsCacheMisses atomic.Int64
	mappingsCacheHits      atomic.Int64
	mappingsCacheMisses    atomic.Int64
	rolesCacheHits         atomic.Int64
	rolesCacheMisses       atomic.Int64

	// ADR-0009 metrics for the dynamic-roles catalog path.
	rolesInvalidations         *gincommon.CounterVec
	rolesCatalogRequestSeconds *gincommon.HistogramVec

	// dependencyRequestSeconds is the shared Tier 1 platform_dependency_request_seconds
	// registered via gincommon.NewSharedHistogramVec. During the backward-compat migration
	// period it co-exists with catalogRequestSeconds and rolesCatalogRequestSeconds; both
	// service-specific histograms and this shared one are observed on every catalog call.
	// Labels: dependency (catalog-departments | catalog-roles), operation, outcome.
	dependencyRequestSeconds *gincommon.HistogramVec

	// Enterprise Platform Observability Standard — Tier 3 latency histograms.
	// Counters alone (writes_total, resolution_calls_total) do not expose
	// latency distribution. These histograms fill that gap so alert rules can
	// fire on write p99 and resolution p99 without relying solely on the HTTP
	// layer's platform_http_request_duration_seconds (which covers only the
	// outer transport and not the advisory-lock wait on the DB side).
	writeDurationSeconds      *gincommon.HistogramVec // iam_group_mapping_write_duration_seconds{mapping_type, result}
	resolutionDurationSeconds *gincommon.HistogramVec // iam_group_mapping_resolution_duration_seconds{result}

	// unknownEventTypes bounds the event_type label of
	// iam_group_mapping_unknown_event_acknowledged_total and
	// iam_group_mapping_dead_lettered_messages_total: its values come
	// from whatever an upstream producer sends, so without a cap one
	// misbehaving producer could mint an unbounded number of series.
	unknownEventTypesMu sync.Mutex
	unknownEventTypes   map[string]struct{}
}

// maxUnknownEventTypes is how many distinct event_type label values
// iam_group_mapping_unknown_event_acknowledged_total and
// iam_group_mapping_dead_lettered_messages_total track per process (one
// shared set); any further type is counted under unknownEventTypeOther.
const (
	maxUnknownEventTypes  = 20
	unknownEventTypeOther = "other"
)

// Cache key labels reported on the iam_group_mapping_cache_* metrics.
const (
	CacheKeyDepartments = "gm:departments"
	CacheKeyMappings    = "gm:mappings"
	// CacheKeyRoles is the label for the gm:roles:{tenant} cache region
	// introduced in ADR-0009 (Option C — dynamic tenant-level roles).
	CacheKeyRoles = "gm:roles"
)

// Dependency and operation label values for platform_dependency_request_seconds
// (Tier 1, proposed, co-registered via gincommon.NewSharedHistogramVec). These
// mirror the catalog clients' calls and are the values used in alert selectors.
const (
	DependencyCatalogDepartments = "catalog-departments"
	DependencyCatalogRoles       = "catalog-roles"
	OperationGetDepartments      = "get_departments"
	OperationGetRoles            = "get_roles"
)

// metricPrefix is the Tier 3 prefix gincommon derives from Domain and
// ServiceName; gincommon.NewCounterVec rejects any other.
const metricPrefix = "iam_group_mapping_"

var (
	registerOnce sync.Once
	live         *Metrics
	registerErr  error
)

// NewMetrics registers every collector onto gincommon's Prometheus
// registerer (same registry and const labels as HTTP metrics). Call once at
// startup AFTER ObservabilityMiddlewares has run and BEFORE the /metrics
// endpoint is served. Idempotent.
func NewMetrics() (*Metrics, error) {
	registerOnce.Do(func() {
		live, registerErr = newMetrics(gincommon.MetricsRegisterer())
	})
	return live, registerErr
}

// NewMetricsOn builds and registers every instrument onto an isolated
// registerer. Tests that must not pollute the process-wide gincommon
// registry use this (after InitForTest, or any other gincommon
// initialization); the composition root calls NewMetrics().
func NewMetricsOn(reg gincommon.Registerer) (*Metrics, error) {
	return newMetrics(reg)
}

func newMetrics(reg gincommon.Registerer) (*Metrics, error) {
	// Every collector is built and registered by platform-gincommon, with
	// its const labels and its Tier 3 naming checks — this service never
	// constructs a Prometheus collector itself.
	m := &Metrics{}
	var err error
	counterVec := func(name, help string, labels ...string) *gincommon.CounterVec {
		if err != nil {
			return nil
		}
		var c *gincommon.CounterVec
		c, err = gincommon.NewCounterVec(reg, metricPrefix+name, help, labels...)
		return c
	}
	gaugeVec := func(name, help string, labels ...string) *gincommon.GaugeVec {
		if err != nil {
			return nil
		}
		var g *gincommon.GaugeVec
		g, err = gincommon.NewGaugeVec(reg, metricPrefix+name, help, labels...)
		return g
	}
	histogramVec := func(name, help string, buckets []float64, labels ...string) *gincommon.HistogramVec {
		if err != nil {
			return nil
		}
		var h *gincommon.HistogramVec
		h, err = gincommon.NewHistogramVec(reg, metricPrefix+name, help, buckets, labels...)
		return h
	}

	m.writesTotal = counterVec("writes_total",
		"Total reconcile writes, by mapping type and result", "mapping_type", "result")
	m.resolutionCalls = counterVec("resolution_calls_total",
		"Total JIT group-resolution calls (GM-I1), by result", "result")
	m.offboardingCascade = counterVec("tenant_offboarding_cascade_total",
		"Total tenant offboarding cascade deletions, by result", "result")
	m.cacheRequests = counterVec("cache_requests_total",
		"Cache lookups by key (gm:departments, gm:mappings, gm:roles) and result (hit, miss) — rate() this for a windowed hit ratio with a traffic guard", "key", "result")
	m.unknownEvents = counterVec("unknown_event_acknowledged_total",
		"Inbound events silently acknowledged because no handler is wired for the type — sustained nonzero rate means a producer added a new type", "consumer", "event_type")
	m.invalidationFails = counterVec("cache_invalidation_failures_total",
		"Post-commit gm:mappings invalidations that failed after retry — admin reads for that tenant may be stale for up to the 120s TTL")
	m.catalogInvalidations = counterVec("catalog_invalidations_total",
		"gm:departments cache invalidations triggered by DepartmentCatalogChanged events from catalog-groupmap-q, by result", "result")
	m.cacheHitRatio = gaugeVec("cache_hit_ratio",
		"Ratio of cache hits to total lookups since process start, by key (gm:departments, gm:mappings, gm:roles)", "key")
	m.dbUp = gaugeVec("db_up",
		"1 if the last real Postgres readiness ping succeeded, 0 if it failed")
	m.deadLetters = counterVec("dead_lettered_messages_total",
		"Messages on their way to the DLQ, by queue, event_type and this service's reason: retries_exhausted (the 5th and last delivery, which platform-events then forwards; platform_dlq_messages_total{reason=max_receive_count}) or a permanent reject the consumer forwarded at once (malformed_envelope, payload_mismatch, stale_purge, schema_violation; platform_dlq_messages_total{reason=explicit})", "queue", "event_type", "reason")
	m.requestTimeouts = counterVec("request_timeouts_total",
		"Requests answered 503 request_timeout by this service's own handlers (a deadline or statement timeout expired), by route template. platform_http_request_timeouts_total counts only timeouts no handler answered, which these handlers never leave", "route")
	// catalog_request_seconds records per-call latency for CAT-I1
	// fetchDepartments (GM-GAP-005). Labels are limited to outcome
	// (success/error) to keep cardinality bounded.
	m.catalogRequestSeconds = histogramVec("catalog_request_seconds",
		"CAT-I1 /api/v1/internal/departments HTTP call duration (fetchDepartments), by outcome",
		[]float64{.01, .025, .05, .1, .25, .5, 1},
		"outcome")

	// ADR-0009: roles catalog metrics — same pattern as the departments ones.
	m.rolesInvalidations = counterVec("roles_invalidations_total",
		"gm:roles cache invalidations triggered by RoleCatalogChanged events from catalog-groupmap-roles-q, by result", "result")
	m.rolesCatalogRequestSeconds = histogramVec("roles_catalog_request_seconds",
		"CAT-I3 /api/v1/internal/roles HTTP call duration, by outcome",
		[]float64{.01, .025, .05, .1, .25, .5, 1},
		"outcome")

	// Enterprise Platform Observability Standard — Tier 3 latency histograms.
	// Write buckets cover advisory-lock wait + DB write (p99 ≤ 5s):
	//   .025 .05 .1 .25 .5 1 2.5 5
	// Resolution buckets cover live Postgres read (SLO p99 ≤ 50ms, p99.9 ≤ 200ms):
	//   .005 .01 .025 .05 .1 .2 .5 1
	m.writeDurationSeconds = histogramVec("write_duration_seconds",
		"GM-2/GM-4/GM-5 reconcile write end-to-end latency (advisory-lock wait + DB write), by mapping type and result",
		[]float64{.025, .05, .1, .25, .5, 1, 2.5, 5},
		"mapping_type", "result")
	m.resolutionDurationSeconds = histogramVec("resolution_duration_seconds",
		"GM-I1 live Postgres group-resolution latency (all three tables in one transaction), by result",
		[]float64{.005, .01, .025, .05, .1, .2, .5, 1},
		"result")

	if err != nil {
		return nil, err
	}

	// Tier 1 shared metric: platform_dependency_request_seconds (registry status: proposed).
	// Co-registered via NewSharedHistogramVec so this service's catalog API calls appear
	// alongside other services' dependency observations in cross-domain aggregations.
	// Emitted in parallel with the two Tier 3 catalog histograms (migration Phase 1).
	m.dependencyRequestSeconds, err = gincommon.NewSharedHistogramVec(reg, "platform_dependency_request_seconds")
	if err != nil {
		return nil, err
	}

	// Pre-initialize catalog invalidation results at 0 so an alert on a
	// sustained error rate sees the series from startup, not only after the
	// first DepartmentCatalogChanged / RoleCatalogChanged arrives.
	m.catalogInvalidations.WithLabelValues("success")
	m.catalogInvalidations.WithLabelValues("error")
	m.rolesInvalidations.WithLabelValues("success")
	m.rolesInvalidations.WithLabelValues("error")

	// The offboarding cascade counters ARE pre-initialized at 0: purges are
	// rare and spread across replicas, so a pod's first error would
	// otherwise be the series' first sample, already 1, which increase()
	// and rate() read as no change — GroupMappingOffboardingCascadeFailing
	// (the GDPR-path page) and SLO-3 would miss it. The labelless
	// invalidation counter and db_up are pre-initialized too, because a
	// labelless Vec is not exposed until first use.
	m.offboardingCascade.WithLabelValues("success")
	m.offboardingCascade.WithLabelValues("error")
	m.invalidationFails.WithLabelValues()
	m.dbUp.WithLabelValues().Set(0)

	// The ratio gauge is deliberately NOT pre-initialized: a pod that has
	// served no GM-1/3/6 or GM-4 traffic has no ratio, and a synthetic 0
	// made the low-hit-ratio alert fire on idle pods.

	return m, nil
}

// Reasons on iam_group_mapping_dead_lettered_messages_total.
// DLQReasonRetriesExhausted is the 5th and last delivery of a message that
// kept failing (forwarded by platform-events, or left for SQS's redrive when
// forwarding is off). The
// others are permanent rejects the consumer forwards to the DLQ at once
// (consumer.dlqReason), and are also the DLQReason message attribute on the
// forwarded message. platform-events cannot carry them: its
// platform_dlq_messages_total records a handler's own forward as
// reason="explicit".
const (
	DLQReasonRetriesExhausted  = "retries_exhausted"
	DLQReasonMalformedEnvelope = "malformed_envelope"
	DLQReasonPayloadMismatch   = "payload_mismatch"
	DLQReasonStalePurge        = "stale_purge"
	DLQReasonSchemaViolation   = "schema_violation"
)

// DLQReasons lists every iam_group_mapping_dead_lettered_messages_total reason.
var DLQReasons = []string{
	DLQReasonRetriesExhausted, DLQReasonMalformedEnvelope, DLQReasonPayloadMismatch,
	DLQReasonStalePurge, DLQReasonSchemaViolation,
}

// InitDeadLetterSeries creates queue's dead-letter counter for eventType
// under every reason at 0. Purges and dead-letters are rare, so without it a pod's
// first one would be its series' first sample, which increase() and rate()
// read as no change. (platform-events pre-creates its own Tier 1 series.)
func (m *Metrics) InitDeadLetterSeries(queue, eventType string) {
	if m == nil || m.deadLetters == nil {
		return
	}
	for _, reason := range DLQReasons {
		m.deadLetters.WithLabelValues(queue, m.boundedEventType(eventType), reason)
	}
}

// RecordMessageDeadLettered increments
// iam_group_mapping_dead_lettered_messages_total for one message on its way
// to the DLQ, with one of the DLQReason* reasons. eventType is
// producer-controlled, so it shares the bounded event_type set with
// iam_group_mapping_unknown_event_acknowledged_total.
func (m *Metrics) RecordMessageDeadLettered(queue, eventType, reason string) {
	if m == nil || m.deadLetters == nil {
		return
	}
	m.deadLetters.WithLabelValues(queue, m.boundedEventType(eventType), reason).Inc()
}

// RecordWrite increments iam_group_mapping_writes_total for a reconcile write
// against mappingType ("dept_role", "dept", "tenant_role"), tagged with
// result: "success", "rejected" (a 4xx outcome — validation, forbidden,
// conflict), "canceled" (the client went away first — not a server
// failure, excluded from error-rate alerts), or "error" (a server-side
// failure).
func (m *Metrics) RecordWrite(_ context.Context, mappingType, result string) {
	if m == nil {
		return
	}
	incVec(m.writesTotal, mappingType, result)
}

// RecordResolutionCall increments iam_group_mapping_resolution_calls_total,
// tagged with result ("success", "canceled" or "error").
func (m *Metrics) RecordResolutionCall(_ context.Context, result string) {
	if m == nil {
		return
	}
	incVec(m.resolutionCalls, result)
}

// RecordOffboardingCascade increments
// iam_group_mapping_tenant_offboarding_cascade_total, tagged with result
// ("success" or "error").
func (m *Metrics) RecordOffboardingCascade(_ context.Context, result string) {
	if m == nil {
		return
	}
	incVec(m.offboardingCascade, result)
}

// RecordCacheHit feeds iam_group_mapping_cache_requests_total and the
// iam_group_mapping_cache_hit_ratio gauge for the named cache region
// (CacheKeyDepartments, CacheKeyMappings, or CacheKeyRoles).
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
	case CacheKeyRoles:
		hits, misses = &m.rolesCacheHits, &m.rolesCacheMisses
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
	incVec(m.cacheRequests, key, result)
	total := hits.Load() + misses.Load()
	ratio := 0.0
	if total > 0 {
		ratio = float64(hits.Load()) / float64(total)
	}
	setVec(m.cacheHitRatio, ratio, key)
}

// RecordUnknownEventAcknowledged increments
// iam_group_mapping_unknown_event_acknowledged_total for a silently-acked
// inbound type with no wired handler (iam-realm-provisioner /
// iam-org-membership forward-compat path).
func (m *Metrics) RecordUnknownEventAcknowledged(consumer, eventType string) {
	if m == nil {
		return
	}
	incVec(m.unknownEvents, consumer, m.boundedEventType(eventType))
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

// RecordCatalogInvalidation increments
// iam_group_mapping_catalog_invalidations_total for a gm:departments
// invalidation triggered by a DepartmentCatalogChanged event.
// result is "success" or "error".
func (m *Metrics) RecordCatalogInvalidation(result string) {
	if m == nil {
		return
	}
	incVec(m.catalogInvalidations, result)
}

// RecordRolesInvalidation increments
// iam_group_mapping_roles_invalidations_total for a gm:roles cache invalidation
// triggered by a RoleCatalogChanged event (ADR-0009).
// result is "success" or "error".
func (m *Metrics) RecordRolesInvalidation(result string) {
	if m == nil {
		return
	}
	incVec(m.rolesInvalidations, result)
}

// RecordRolesCatalogRequest observes one CAT-I3 /api/v1/internal/roles HTTP
// call in iam_group_mapping_roles_catalog_request_seconds{outcome} (ADR-0009)
// and, in parallel, in platform_dependency_request_seconds{dependency=
// catalog-roles, operation=get_roles, outcome} (migration Phase 1).
func (m *Metrics) RecordRolesCatalogRequest(durationSecs float64, success bool) {
	if m == nil || m.rolesCatalogRequestSeconds == nil {
		return
	}
	outcome := "error"
	if success {
		outcome = "success"
	}
	m.rolesCatalogRequestSeconds.WithLabelValues(outcome).Observe(durationSecs)
	if m.dependencyRequestSeconds != nil {
		m.dependencyRequestSeconds.WithLabelValues(DependencyCatalogRoles, OperationGetRoles, outcome).Observe(durationSecs)
	}
}

// RecordCacheInvalidationFailure increments
// iam_group_mapping_cache_invalidation_failures_total.
func (m *Metrics) RecordCacheInvalidationFailure() {
	if m == nil {
		return
	}
	incVec(m.invalidationFails)
}

// InitRequestTimeoutSeries creates iam_group_mapping_request_timeouts_total
// at 0 for each route, so GroupMappingRequestTimeouts' increase() sees the
// first timeout after a restart.
func (m *Metrics) InitRequestTimeoutSeries(routes ...string) {
	if m == nil || m.requestTimeouts == nil {
		return
	}
	for _, r := range routes {
		m.requestTimeouts.WithLabelValues(r)
	}
}

// RecordRequestTimeout increments iam_group_mapping_request_timeouts_total
// for a request a handler answered 503 request_timeout. route is the gin
// route template (bounded), never the raw path.
func (m *Metrics) RecordRequestTimeout(route string) {
	if m == nil || m.requestTimeouts == nil {
		return
	}
	m.requestTimeouts.WithLabelValues(route).Inc()
}

// SetDBUp sets iam_group_mapping_db_up from the latest readiness check.
func (m *Metrics) SetDBUp(up bool) {
	if m == nil {
		return
	}
	v := 0.0
	if up {
		v = 1
	}
	setVec(m.dbUp, v)
}

// RecordWriteDuration observes one GM-2/GM-4/GM-5 reconcile write in
// iam_group_mapping_write_duration_seconds{mapping_type, result}.
// mappingType and result mirror RecordWrite's label values.
// Call this alongside RecordWrite, timing from before acquireWrite returns
// to after the repository call returns.
func (m *Metrics) RecordWriteDuration(_ context.Context, mappingType, result string, durationSecs float64) {
	if m == nil || m.writeDurationSeconds == nil {
		return
	}
	m.writeDurationSeconds.WithLabelValues(mappingType, result).Observe(durationSecs)
}

// RecordResolutionDuration observes one GM-I1 live group-resolution call in
// iam_group_mapping_resolution_duration_seconds{result}.
// result mirrors RecordResolutionCall's label values ("success", "canceled", "error").
func (m *Metrics) RecordResolutionDuration(_ context.Context, result string, durationSecs float64) {
	if m == nil || m.resolutionDurationSeconds == nil {
		return
	}
	m.resolutionDurationSeconds.WithLabelValues(result).Observe(durationSecs)
}

func incVec(c *gincommon.CounterVec, labelValues ...string) {
	if c != nil {
		c.WithLabelValues(labelValues...).Inc()
	}
}

func setVec(g *gincommon.GaugeVec, v float64, labelValues ...string) {
	if g != nil {
		g.WithLabelValues(labelValues...).Set(v)
	}
}

// RecordCatalogRequest observes one CAT-I1 fetchDepartments HTTP call in
// iam_group_mapping_catalog_request_seconds{outcome} and, in parallel, in the
// shared platform_dependency_request_seconds{dependency=catalog-departments,
// operation=get_departments, outcome} (migration Phase 1; both emitted until
// governance ratifies the platform metric and dashboards/alerts are migrated).
// Implements port.MetricsRecorder.
func (m *Metrics) RecordCatalogRequest(durationSecs float64, success bool) {
	if m == nil || m.catalogRequestSeconds == nil {
		return
	}
	outcome := "error"
	if success {
		outcome = "success"
	}
	m.catalogRequestSeconds.WithLabelValues(outcome).Observe(durationSecs)
	if m.dependencyRequestSeconds != nil {
		m.dependencyRequestSeconds.WithLabelValues(DependencyCatalogDepartments, OperationGetDepartments, outcome).Observe(durationSecs)
	}
}

// MetricsHandler serves gincommon's registry (gincommon.MetricsRegisterer):
// gincommon's platform_http_* metrics plus every collector this service,
// platform-events and platform-pgcommon registered there.
func MetricsHandler() http.Handler { return gincommon.MetricsHandler() }
