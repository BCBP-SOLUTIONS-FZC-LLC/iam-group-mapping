package main

import (
	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

const serviceName = "group-mapping-jit-config"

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
func gincommonConfig(logger port.Logger) gincommon.Config {
	return gincommon.Config{
		Logger:       logger,
		ServiceName:  resolveServiceName(),
		BuildVersion: getEnv("BUILD_VERSION", buildVersion),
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
//     {service, version} const labels. NewRouter applies the same
//     middleware slice; gincommon's metrics.Init is sync.Once.
func setupTelemetry(logger port.Logger) (cfg gincommon.Config, tracer observability.Tracer, shutdown func()) {
	cfg = gincommonConfig(logger)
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
