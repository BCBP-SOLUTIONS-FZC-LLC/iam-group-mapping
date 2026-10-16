package observability

import (
	"context"
	"net/http"

	gincommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/gincommon"
)

// Tracing is platform-gincommon's: gincommon.InitTracingWithConfig
// (cmd/group-mapping/telemetry.go) installs the TracerProvider, OTLP
// exporter and W3C propagator, and these names forward to gincommon's
// public tracing API. Nothing in this service imports OpenTelemetry
// (golangci depguard enforces it).

// Tracer starts spans on gincommon's TracerProvider.
type Tracer = gincommon.Tracer

// Span is a span started by a Tracer.
type Span = gincommon.Span

// NewTracer returns a tracer for scope from gincommon's TracerProvider.
func NewTracer(scope string) Tracer { return gincommon.NewTracer(scope) }

// NoopTracer returns a tracer that records nothing (tests, tools).
func NoopTracer() Tracer { return gincommon.NoopTracer() }

// TraceID returns the trace ID of the span in ctx, or "" if there is none.
func TraceID(ctx context.Context) string { return gincommon.SpanTraceID(ctx) }

// RecordSpanError records err on the span in ctx and marks it failed.
func RecordSpanError(ctx context.Context, err error, status string) {
	gincommon.RecordSpanError(ctx, err, status)
}

// InjectTraceContext writes the W3C trace context from ctx onto an outbound
// request's headers, via gincommon's propagator.
func InjectTraceContext(ctx context.Context, header http.Header) {
	gincommon.InjectTraceContext(ctx, header)
}

// NewPgTracer returns platform-pgcommon's Config.Tracer (StartSpan) backed
// by gincommon's TracerProvider, so db.query spans export with HTTP spans.
func NewPgTracer(scope string) *gincommon.SpanTracer {
	if scope == "" {
		scope = "group-mapping-jit-config"
	}
	return gincommon.NewSpanTracer(scope)
}
