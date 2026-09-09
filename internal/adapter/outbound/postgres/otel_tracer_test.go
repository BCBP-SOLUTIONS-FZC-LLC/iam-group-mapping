package postgres

import (
	"context"
	"testing"
)

func TestNewOTelTracer_StartSpan(t *testing.T) {
	tr := NewOTelTracer("test")
	ctx, end := tr.StartSpan(context.Background(), "db.query")
	if ctx == nil {
		t.Fatal("expected non-nil span context")
	}
	end()
}

func TestNewOTelTracer_EmptyServiceName(t *testing.T) {
	tr := NewOTelTracer("")
	if tr == nil || tr.tracer == nil {
		t.Fatal("expected tracer even with empty service name")
	}
}
