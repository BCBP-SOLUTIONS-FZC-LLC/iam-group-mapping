package main

import (
	"context"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/pkg/gincommon"
)

const serviceName = "group-mapping-jit-config"

// telemetry owns every OpenTelemetry provider this process creates, so
// main can shut them down cleanly on exit.
type telemetry struct {
	shutdownTracing func()
	MeterProvider   *sdkmetric.MeterProvider
	Tracer          trace.Tracer
	Meter           metric.Meter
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

	shutdownTracing := gincommon.InitTracing(serviceName, buildVersion, cfg.OTELExporterOTLPEndpoint)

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
		shutdownTracing: shutdownTracing,
		MeterProvider:   meterProvider,
		Tracer:          otel.Tracer(serviceName),
		Meter:           meterProvider.Meter(serviceName),
	}, nil
}

func (t *telemetry) Shutdown(ctx context.Context) {
	t.shutdownTracing()
	if err := t.MeterProvider.Shutdown(ctx); err != nil {
		slog.Error("meter provider shutdown failed", slog.String("error", err.Error()))
	}
}
