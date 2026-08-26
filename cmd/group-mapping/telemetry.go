package main

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

const serviceName = "group-mapping-jit-config"

// telemetry owns every OpenTelemetry provider this process creates, so
// main can shut them down cleanly on exit.
type telemetry struct {
	MeterProvider *sdkmetric.MeterProvider
	Tracer        trace.Tracer
	Meter         metric.Meter
}

// setupTelemetry wires the OpenTelemetry SDK. Tracing is bootstrapped by
// platform-gincommon's InitTracing (OTLP/gRPC, matching every sibling
// service — iam-user-profile calls the equivalent InitTracingFromEnv),
// which also installs the global W3C traceparent/baggage propagator this
// service's otelgin ingress middleware and catalogclient's outbound
// injectTraceContext both depend on — previously nothing ever called
// otel.SetTextMapPropagator, so incoming/outgoing trace linkage was
// silently broken. Metrics are NOT covered by gincommon at all (it only
// wires its own internal Gin-request Prometheus counters, not an OTel
// MeterProvider for application-level instruments), so this service still
// builds its own Prometheus-backed MeterProvider for cmd/group-mapping's
// /metrics endpoint.
//
// InitTracing's returned shutdown closure is discarded here — it's just
// the package-level gincommon/otel.Shutdown function (see
// platform-gincommon/internal/adapter/outbound/otel/setup.go), which
// (*telemetry).Shutdown below calls via gincommon.Shutdown(logger)
// instead, so the tracer provider and the Zap logger's buffered writes
// flush together in one call, matching iam-org-membership's own shutdown
// sequence.
//
// OTEL_EXPORTER_OTLP_ENDPOINT must be a bare host:port (gincommon's
// exporter uses otlptracegrpc.WithEndpoint, not WithEndpointURL — a
// "http://" scheme prefix is rejected). OTEL_EXPORTER_OTLP_INSECURE=true
// and OTEL_TRACES_SAMPLER_RATIO=1 are required to preserve this service's
// previous always-sample, plaintext-collector behavior: gincommon's own
// defaults are secure-by-default (TLS) and 10%-sampled-in-production
// otherwise (see platform-gincommon/internal/config/env.go).
func setupTelemetry(cfg config) (*telemetry, error) {
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(
		semconv.ServiceName(serviceName),
		semconv.DeploymentEnvironment(cfg.Environment),
	))
	if err != nil {
		return nil, fmt.Errorf("build otel resource: %w", err)
	}

	gincommon.InitTracing(serviceName, buildVersion, cfg.OTELExporterOTLPEndpoint)

	promExporter, err := prometheus.New()
	if err != nil {
		return nil, fmt.Errorf("build prometheus exporter: %w", err)
	}
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(promExporter),
		sdkmetric.WithResource(res),
	)
	otel.SetMeterProvider(meterProvider)

	return &telemetry{
		MeterProvider: meterProvider,
		Tracer:        otel.Tracer(serviceName),
		Meter:         meterProvider.Meter(serviceName),
	}, nil
}

// Shutdown flushes tracing (via gincommon.Shutdown, which stops the active
// TracerProvider) and the Zap logger's buffered log entries (Shutdown
// calls logger.Sync() when the concrete logger implements it, which the
// gincommon-backed logger built in main() does), then shuts down the
// OTel MeterProvider gincommon has no equivalent for.
func (t *telemetry) Shutdown(ctx context.Context, logger port.Logger) {
	if err := gincommon.Shutdown(logger); err != nil {
		logger.Error("logger/tracer flush error", map[string]any{"error": err.Error()})
	}
	if err := t.MeterProvider.Shutdown(ctx); err != nil {
		logger.Error("meter provider shutdown failed", map[string]any{"error": err.Error()})
	}
}
