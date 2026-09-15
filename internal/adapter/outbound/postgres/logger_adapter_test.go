package postgres_test

import (
	"testing"

	pgdomain "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/pkg/domain"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/iam-group-mapping/internal/adapter/outbound/postgres"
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

func TestLoggerAdapter_DelegatesEachLevel_ConvertingFieldsToMap(t *testing.T) {
	tests := []struct {
		name string
		call func(postgres.LoggerAdapter)
		want string
	}{
		{"Debug", func(a postgres.LoggerAdapter) { a.Debug("m", pgdomain.Field{Key: "k", Value: "v"}) }, "debug"},
		{"Info", func(a postgres.LoggerAdapter) { a.Info("m", pgdomain.Field{Key: "k", Value: "v"}) }, "info"},
		{"Warn", func(a postgres.LoggerAdapter) { a.Warn("m", pgdomain.Field{Key: "k", Value: "v"}) }, "warn"},
		{"Error", func(a postgres.LoggerAdapter) { a.Error("m", pgdomain.Field{Key: "k", Value: "v"}) }, "error"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeLogger{}
			tc.call(postgres.NewLoggerAdapter(fake))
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

func TestLoggerAdapter_NoFields_EmptyMap(t *testing.T) {
	fake := &fakeLogger{}
	postgres.NewLoggerAdapter(fake).Info("m")
	if len(fake.fields) != 0 {
		t.Fatalf("expected no fields, got %v", fake.fields)
	}
}

func TestLoggerAdapter_MultipleFields_AllConverted(t *testing.T) {
	fake := &fakeLogger{}
	postgres.NewLoggerAdapter(fake).Warn("m",
		pgdomain.Field{Key: "a", Value: 1},
		pgdomain.Field{Key: "b", Value: "two"},
	)
	if fake.fields["a"] != 1 || fake.fields["b"] != "two" {
		t.Fatalf("expected both fields converted, got %v", fake.fields)
	}
}
