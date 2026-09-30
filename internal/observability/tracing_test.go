package observability_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

func TestNewPgTracer_StartSpan(t *testing.T) {
	for _, scope := range []string{"test", ""} {
		tr := observability.NewPgTracer(scope)
		ctx, end := tr.StartSpan(context.Background(), "db.query")
		if ctx == nil {
			t.Fatalf("scope %q: expected non-nil span context", scope)
		}
		end()
	}
}

func TestTracingHelpers_NoSpan(t *testing.T) {
	ctx := context.Background()
	if id := observability.TraceID(ctx); id != "" {
		t.Fatalf("expected no trace id without a span, got %q", id)
	}
	observability.RecordSpanError(ctx, errors.New("boom"), "internal_server_error") // no-op span, must not panic
	h := http.Header{}
	observability.InjectTraceContext(ctx, h) // no span: nothing to inject
	_, span := observability.NoopTracer().Start(ctx, "x")
	span.End()
}
