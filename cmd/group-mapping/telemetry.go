package main

import (
	"fmt"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audit"
	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
	pgmetrics "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgmetrics"
	consumeradapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// serviceName is the default service label / OTel service.name. It must
// keep gincommon's derived Tier 3 prefix iam_group_mapping_ (see
// observability.ServiceName).
const serviceName = observability.ServiceName

// resolveServiceName returns the OTel/Prometheus service name: APP_NAME
// when set, otherwise serviceName. internal/adapter/inbound/http.NewRouter
// resolves its own ObservabilityMiddlewares Config the same way, so the
// composition-root call here and NewRouter's second call never disagree
// about which service their metrics/traces/logs belong to.
func resolveServiceName() string {
	return getEnv("APP_NAME", serviceName)
}

// gincommonConfig is the shared Config ObservabilityMiddlewares is called
// with both at composition-root (metrics init) and in NewRouter (the actual
// middleware slice). gincommon accepts the second call only with the same
// identity (it panics with ErrIdentityMismatch otherwise).
//
// Domain and Environment are the platform standard's required identity:
// gincommon puts {domain, service, environment} on every gincommon and
// business collector, so no instrumentation call site can omit or misspell
// them. Environment is ENVIRONMENT normalized to the registry vocabulary
// (production -> prod), set explicitly so that gincommon, platform-events
// and platform-pgcommon (libraryIdentity) all label the same value instead
// of each reading APP_ENV/ENVIRONMENT themselves.
func gincommonConfig(logger port.Logger, environment string) gincommon.Config {
	return gincommon.Config{
		Logger:       logger,
		ServiceName:  resolveServiceName(),
		BuildVersion: getEnv("BUILD_VERSION", buildVersion),
		Domain:       observability.Domain,
		Environment:  observability.MetricsEnvironment(environment),
	}
}

// setupTelemetry wires logs/metrics/traces through platform-gincommon:
//  1. InitTracingWithConfig installs the TracerProvider first, with the SAME
//     identity metrics carry (service, version, domain, environment) and the
//     process logger, so spans are exported under service.namespace=iam and
//     the normalized deployment.environment.name, whatever APP_ENV and
//     OBSERVABILITY_DOMAIN say, and tracing init warnings reach the
//     structured log instead of stderr. gincommon reads the OTEL_* env
//     itself (OTEL_EXPORTER_OTLP_ENDPOINT defaults to "localhost:4317";
//     plaintext export and the sample ratio default from APP_ENV, which is
//     why Helm sets OTEL_EXPORTER_OTLP_INSECURE and the ratio explicitly).
//  2. ObservabilityMiddlewares is gincommon's public metrics-init API —
//     call it before any collector registration so business / events /
//     pgcommon metrics land on MetricsRegisterer with matching
//     {domain, service, environment} const labels. NewRouter repeats the
//     same identity; gincommon panics on a different one.
//
// tracingConfig gives tracing the exact identity the metrics carry, so traces
// never fall back to APP_ENV / OBSERVABILITY_DOMAIN for it. The OTEL_* export
// settings are left to gincommon's env reading.
func tracingConfig(cfg gincommon.Config, logger port.Logger) gincommon.TracingConfig {
	return gincommon.TracingConfig{
		ServiceName:  cfg.ServiceName,
		BuildVersion: cfg.BuildVersion,
		Domain:       cfg.Domain,
		Environment:  cfg.Environment,
		Logger:       logger,
	}
}

func setupTelemetry(logger port.Logger, environment string) (cfg gincommon.Config, tracer observability.Tracer, shutdown func(), err error) {
	cfg = gincommonConfig(logger, environment)
	shutdownTracing, err := gincommon.InitTracingWithConfig(tracingConfig(cfg, logger))
	if err != nil {
		return cfg, nil, nil, fmt.Errorf("init tracing: %w", err)
	}
	_ = gincommon.ObservabilityMiddlewares(cfg)
	return cfg, observability.NewTracer(cfg.ServiceName), func() {
		shutdownTracing()
		if err := gincommon.Shutdown(logger); err != nil {
			logger.Error("logger/tracer flush error", map[string]any{"error": err.Error()})
		}
	}, nil
}

// initMetrics registers every collector /metrics serves beyond gincommon's
// own: the business metrics (observability.NewMetrics), then
// platform-events' Tier 1 consumer metrics, platform-pgcommon's
// platform_db_* collectors and platform-audit's platform_audit_* ones. All of them share gincommon's registerer, so one
// scrape on METRICS_PORT serves HTTP + business + events + pg together.
// The libraries get gincommon.MetricsRegisterer() itself, not a labeling
// wrapper: they apply the same {domain, service, environment} identity
// (cfg's) themselves, and a wrapper adding the labels again would make their
// registration fail. Registration warnings (one library metric disabled) are
// logged; an invalid identity fails startup. Call after setupTelemetry and
// BEFORE pgcommon.NewPool: the pool registers its connection gauges only if
// pgmetrics is initialized. cmd/group-mapping/metrics_contract_test.go
// checks the result against deploy/monitoring/metrics-inventory.yaml.
func initMetrics(cfg gincommon.Config, logger port.Logger) (*observability.Metrics, error) {
	metrics, err := observability.NewMetrics()
	if err != nil {
		return nil, fmt.Errorf("build metrics: %w", err)
	}
	reg := gincommon.MetricsRegisterer()
	// WithEventTypes pre-registers the consumed type as a known event_type
	// label value, so it never competes for the open slots a producer's
	// unexpected types fill (those fold into "__other__").
	eventsWarnings, err := events.InitMetrics(events.MetricsIdentity{
		Domain: cfg.Domain, Service: cfg.ServiceName, Environment: cfg.Environment,
	}, reg, events.WithEventTypes(consumeradapter.ConsumedEventTypes...))
	if err != nil {
		return nil, fmt.Errorf("platform-events metrics: %w", err)
	}
	pgWarnings, err := pgmetrics.InitWithIdentity(pgmetrics.Identity{
		Domain: cfg.Domain, Service: cfg.ServiceName, Environment: cfg.Environment,
	}, reg)
	if err != nil {
		return nil, fmt.Errorf("platform-pgcommon metrics: %w", err)
	}
	// platform-audit's platform_audit_* collectors (outbox backlog,
	// deliveries, invalid entries), with the same identity.
	auditWarnings, err := audit.InitMetrics(audit.MetricsIdentity{
		Domain: cfg.Domain, Service: cfg.ServiceName, Environment: cfg.Environment,
	}, reg)
	if err != nil {
		return nil, fmt.Errorf("platform-audit metrics: %w", err)
	}
	if logger != nil {
		for _, w := range auditWarnings {
			logger.Warn("platform-audit metric not registered", map[string]any{"error": w.Error()})
		}
		for _, w := range eventsWarnings {
			logger.Warn("platform-events metric not registered", map[string]any{"error": w.Error()})
		}
		for _, w := range pgWarnings {
			logger.Warn("platform-pgcommon metric not registered", map[string]any{"error": w.Error()})
		}
	}
	return metrics, nil
}
