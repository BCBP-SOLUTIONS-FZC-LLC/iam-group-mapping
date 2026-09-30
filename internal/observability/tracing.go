package observability

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Tracing goes through platform-gincommon: gincommon.InitTracing
// (cmd/group-mapping/telemetry.go) installs the process's TracerProvider,
// OTLP exporter and W3C propagator, and ObservabilityMiddlewares opens the
// HTTP server span. This file is the ONLY place in the service that touches
// the OpenTelemetry API — it hands out tracers from, and injects context
// with, exactly what gincommon installed (golangci depguard enforces it).
// platform-gincommon v1.3.0 exposes no tracer/span/propagation API of its
// own, so these thin wrappers stand in until it does.

// Tracer starts spans on gincommon's TracerProvider. It is an alias so
// callers use Start/End without importing OpenTelemetry.
type Tracer = trace.Tracer

// Span is a span started by a Tracer.
type Span = trace.Span

// NewTracer returns a tracer for the instrumentation scope (typically the
// service name) from the TracerProvider gincommon.InitTracing installed.
func NewTracer(scope string) Tracer {
	return otel.Tracer(scope)
}

// NoopTracer returns a tracer that records nothing (tests, tools).
func NoopTracer() Tracer {
	return noop.NewTracerProvider().Tracer("noop")
}

// TraceID returns the trace ID of the span in ctx, or "" if there is none.
func TraceID(ctx context.Context) string {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		return sc.TraceID().String()
	}
	return ""
}

// RecordSpanError records err on the span in ctx and marks it failed with
// status — used for unclassified (500) errors.
func RecordSpanError(ctx context.Context, err error, status string) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, status)
}

// InjectTraceContext writes the W3C traceparent (and baggage, if enabled)
// from ctx onto an outbound request's headers, using the propagator
// gincommon installed — the context-based counterpart of
// gincommon.PropagateHeaders, for call sites without a *gin.Context.
func InjectTraceContext(ctx context.Context, header http.Header) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(header))
}

// PgTracer adapts gincommon's TracerProvider onto platform-pgcommon's
// Config.Tracer (StartSpan), so every db.query span exports through the
// same pipeline as HTTP spans.
type PgTracer struct {
	tracer Tracer
}

// NewPgTracer returns a pgcommon.Config.Tracer for scope (the service name).
func NewPgTracer(scope string) *PgTracer {
	if scope == "" {
		scope = "group-mapping-jit-config"
	}
	return &PgTracer{tracer: NewTracer(scope)}
}

// StartSpan starts a child span named name and returns the derived context
// plus an end callback. Satisfies platform-pgcommon's Config.Tracer.
func (p *PgTracer) StartSpan(ctx context.Context, name string) (spanCtx context.Context, end func()) {
	spanCtx, span := p.tracer.Start(ctx, name)
	return spanCtx, func() { span.End() }
}
