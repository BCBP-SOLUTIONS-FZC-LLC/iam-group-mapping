package observability_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

type fakeLogger struct {
	level  string
	msg    string
	fields map[string]any
}

func (f *fakeLogger) Debug(msg string, fields map[string]any) { f.record("debug", msg, fields) }
func (f *fakeLogger) Info(msg string, fields map[string]any)  { f.record("info", msg, fields) }
func (f *fakeLogger) Warn(msg string, fields map[string]any)  { f.record("warn", msg, fields) }
func (f *fakeLogger) Error(msg string, fields map[string]any) { f.record("error", msg, fields) }

func (f *fakeLogger) record(level, msg string, fields map[string]any) {
	f.level, f.msg, f.fields = level, msg, fields
}

func TestSlogStyleLogger_DelegatesEachLevel(t *testing.T) {
	tests := []struct {
		name string
		call func(observability.SlogStyleLogger)
		want string
	}{
		{"Debug", func(l observability.SlogStyleLogger) { l.Debug("m", "k", "v") }, "debug"},
		{"Info", func(l observability.SlogStyleLogger) { l.Info("m", "k", "v") }, "info"},
		{"Warn", func(l observability.SlogStyleLogger) { l.Warn("m", "k", "v") }, "warn"},
		{"Error", func(l observability.SlogStyleLogger) { l.Error("m", "k", "v") }, "error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeLogger{}
			tc.call(observability.NewSlogStyleLogger(fake))
			if fake.level != tc.want {
				t.Fatalf("expected level %q, got %q", tc.want, fake.level)
			}
			if fake.msg != "m" {
				t.Fatalf("expected msg %q, got %q", "m", fake.msg)
			}
			if fake.fields["k"] != "v" {
				t.Fatalf("expected field k=v, got %v", fake.fields)
			}
		})
	}
}

func TestSlogStyleLogger_ContextVariants_AttachTraceID(t *testing.T) {
	tests := []struct {
		name string
		call func(observability.SlogStyleLogger, context.Context)
		want string
	}{
		{"DebugContext", func(l observability.SlogStyleLogger, ctx context.Context) { l.DebugContext(ctx, "m") }, "debug"},
		{"InfoContext", func(l observability.SlogStyleLogger, ctx context.Context) { l.InfoContext(ctx, "m") }, "info"},
		{"WarnContext", func(l observability.SlogStyleLogger, ctx context.Context) { l.WarnContext(ctx, "m") }, "warn"},
		{"ErrorContext", func(l observability.SlogStyleLogger, ctx context.Context) { l.ErrorContext(ctx, "m") }, "error"},
	}

	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: [16]byte{1}, SpanID: [8]byte{1},
	})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeLogger{}
			tc.call(observability.NewSlogStyleLogger(fake), ctx)
			if fake.level != tc.want {
				t.Fatalf("expected level %q, got %q", tc.want, fake.level)
			}
			if fake.fields["trace_id"] != sc.TraceID().String() {
				t.Fatalf("expected trace_id field %q, got %v", sc.TraceID().String(), fake.fields)
			}
		})
	}
}

func TestSlogStyleLogger_ContextVariant_NoSpan_OmitsTraceID(t *testing.T) {
	fake := &fakeLogger{}
	observability.NewSlogStyleLogger(fake).InfoContext(context.Background(), "m")
	if _, ok := fake.fields["trace_id"]; ok {
		t.Fatalf("expected no trace_id field without a valid span, got %v", fake.fields)
	}
}

func TestSlogStyleLogger_ZeroValue_FallsBackToGincommonLogger_NoPanic(_ *testing.T) {
	var zero observability.SlogStyleLogger
	zero.Debug("m", "k", "v")
	zero.Info("m", "k", "v")
	zero.Warn("m", "k", "v")
	zero.Error("m", "k", "v")
	zero.InfoContext(context.Background(), "m", "k", "v")

	// NewSlogStyleLogger(nil) behaves identically to the zero value.
	observability.NewSlogStyleLogger(nil).Info("m", "k", "v")
}

func TestSlogStyleLogger_OddOrNonStringKey_DroppedNotPanicked(t *testing.T) {
	fake := &fakeLogger{}
	// "trailing" has no paired value, and 42 isn't a string key — both
	// should be silently dropped rather than causing a panic.
	observability.NewSlogStyleLogger(fake).Info("m", "k", "v", 42, "ignored", "trailing")
	if len(fake.fields) != 1 || fake.fields["k"] != "v" {
		t.Fatalf("expected only k=v to survive, got %v", fake.fields)
	}
}

func TestFallbackLogger_IsGincommonAndStable(t *testing.T) {
	a, b := observability.FallbackLogger(), observability.FallbackLogger()
	if a == nil || a != b {
		t.Fatalf("expected one shared fallback logger, got %v / %v", a, b)
	}
	observability.ReportFatal("test fatal path", errors.New("boom")) // must not panic
}
