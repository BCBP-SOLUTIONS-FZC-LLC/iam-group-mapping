package main

import (
	"fmt"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
	pgmetrics "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgmetrics"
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
// with both at composition-root (metrics init) and in NewRouter (the
// actual middleware slice). metrics.Init is sync.Once, so the second
// call is a no-op for collector registration.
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
//  1. InitTracing installs the TracerProvider first — using this process's
//     own already-resolved service name/version plus
//     OTEL_EXPORTER_OTLP_ENDPOINT (defaulting to "localhost:4317",
//     matching gincommon.InitTracingFromEnv's own default) — so any later
//     otel.Tracer (NewOTelTracer, catalogclient) gets a real provider, even
//     when that endpoint env var is unset (dev). Called directly rather
//     than InitTracingFromEnv so startup never has to round-trip these
//     already-known-in-Go values through process-wide os.Setenv calls —
//     env mutation that a prior revision used solely to feed
//     InitTracingFromEnv's own env-reading, with no functional benefit and
//     a real cost: any other code inspecting the environment during or
//     after startup would observe values this process's own logic wrote,
//     not just what was actually configured.
//  2. ObservabilityMiddlewares is gincommon's public metrics-init API —
//     call it before any collector registration so business / events /
//     pgcommon metrics land on MetricsRegisterer with matching
//     {domain, service, environment} const labels. NewRouter applies the same
//     middleware slice; gincommon's metrics.Init is sync.Once.
func setupTelemetry(logger port.Logger, environment string) (cfg gincommon.Config, tracer observability.Tracer, shutdown func()) {
	cfg = gincommonConfig(logger, environment)
	endpoint := getEnv("OTEL_EXPORTER_OTLP_ENDPOINT", "localhost:4317")
	shutdownTracing := gincommon.InitTracing(cfg.ServiceName, cfg.BuildVersion, endpoint)
	_ = gincommon.ObservabilityMiddlewares(cfg)
	return cfg, observability.NewTracer(cfg.ServiceName), func() {
		shutdownTracing()
		if err := gincommon.Shutdown(logger); err != nil {
			logger.Error("logger/tracer flush error", map[string]any{"error": err.Error()})
		}
	}
}

// initMetrics registers every collector /metrics serves beyond gincommon's
// own: the business metrics (observability.NewMetrics), then
// platform-events' Tier 1 consumer metrics and platform-pgcommon's
// platform_db_* collectors. All of them share gincommon's registerer, so one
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
	eventsWarnings, err := events.InitMetrics(events.MetricsIdentity{
		Domain: cfg.Domain, Service: cfg.ServiceName, Environment: cfg.Environment,
	}, reg)
	if err != nil {
		return nil, fmt.Errorf("platform-events metrics: %w", err)
	}
	pgWarnings, err := pgmetrics.InitWithIdentity(pgmetrics.Identity{
		Domain: cfg.Domain, Service: cfg.ServiceName, Environment: cfg.Environment,
	}, reg)
	if err != nil {
		return nil, fmt.Errorf("platform-pgcommon metrics: %w", err)
	}
	if logger != nil {
		for _, w := range eventsWarnings {
			logger.Warn("platform-events metric not registered", map[string]any{"error": w.Error()})
		}
		for _, w := range pgWarnings {
			logger.Warn("platform-pgcommon metric not registered", map[string]any{"error": w.Error()})
		}
	}
	return metrics, nil
}
