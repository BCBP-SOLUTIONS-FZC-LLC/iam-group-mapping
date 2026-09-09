package postgres

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

// OTelTracer adapts the process-global TracerProvider that
// gincommon.InitTracingFromEnv / ObservabilityMiddlewares install onto
// pgcommon.Config.Tracer (StartSpan). Every db.query span therefore
// exports through the same OTLP pipeline as HTTP spans — matching the
// sibling iam-org-membership / iam-realm-provisioner wiring.
type OTelTracer struct {
	tracer trace.Tracer
}

// NewOTelTracer returns a pgcommon.Config.Tracer backed by gincommon's
// global TracerProvider. serviceName becomes the OTel instrumentation
// scope (typically gincommon.Config.ServiceName).
func NewOTelTracer(serviceName string) *OTelTracer {
	if serviceName == "" {
		serviceName = "group-mapping-jit-config"
	}
	return &OTelTracer{tracer: otel.Tracer(serviceName)}
}

// StartSpan starts a child span named name and returns the derived context
// plus an end callback. Satisfies platform-pgcommon's Config.Tracer.
func (o *OTelTracer) StartSpan(ctx context.Context, name string) (spanCtx context.Context, end func()) {
	spanCtx, span := o.tracer.Start(ctx, name)
	return spanCtx, func() { span.End() }
}
