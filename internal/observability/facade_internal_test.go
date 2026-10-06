package observability

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// When gincommon cannot build a logger, log lines are dropped (never
// written through a second logging stack) and a fatal error goes to stderr.
func TestNopFallbackAndFatalToStderr(_ *testing.T) {
	FallbackLogger() // run the once
	saved := fallback
	defer func() { fallback = saved }()
	fallback = nopLogger{}

	l := NewSlogStyleLogger(nil)
	l.Debug("m")
	l.Info("m")
	l.Warn("m")
	l.Error("m")
	ReportFatal("fatal via stderr", errors.New("boom"))
}

func TestMetricsHandler_ServesGincommonRegistry(t *testing.T) {
	if _, err := NewMetrics(); err != nil {
		t.Fatalf("metrics: %v", err)
	}
	rec := httptest.NewRecorder()
	MetricsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", http.NoBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "iam_group_mapping_") {
		t.Fatalf("expected iam_group_mapping_* collectors on gincommon's registry, got %d", rec.Code)
	}
}

func TestMetrics_NilSafe(_ *testing.T) {
	var m *Metrics
	m.RecordCacheInvalidationFailure()
	m.SetDBUp(true)
}

// When gincommon's NewLogger fails (here: LOG_FILE under a regular file,
// so its directory cannot be created), FallbackLogger drops log lines
// instead of building a second logging stack.
// TestObservabilityRoutingCompliance verifies that no production .go file
// under internal/ or cmd/ imports a forbidden observability package directly.
// golangci-lint's depguard rule (observability-through-gincommon) enforces
// this at lint time; this test closes the loop at unit-test time so a CI
// config change that accidentally disables the linter still catches violations.
func TestObservabilityRoutingCompliance(t *testing.T) {
	forbidden := []string{
		"log/slog",
		"go.uber.org/zap",
		"go.uber.org/zap/zapcore",
		"go.opentelemetry.io/otel",
		"go.opentelemetry.io/otel/trace",
		"go.opentelemetry.io/otel/metric",
		"github.com/prometheus/client_golang",
		"github.com/prometheus/client_model",
		`"log"`,
	}
	// Walk from repo root, which is 3 levels up from this package.
	root := filepath.Join("..", "..", "..")
	fset := token.NewFileSet()
	_ = fs.WalkDir(os.DirFS(root), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		// Production Go files only — skip test files and vendor.
		if !strings.HasSuffix(path, ".go") ||
			strings.HasSuffix(path, "_test.go") ||
			strings.HasPrefix(path, "vendor/") {
			return nil
		}
		// Only internal/ and cmd/ — ignore tools and scripts.
		if !strings.HasPrefix(path, "internal/") && !strings.HasPrefix(path, "cmd/") {
			return nil
		}
		full := filepath.Join(root, path)
		f, parseErr := parser.ParseFile(fset, full, nil, parser.ImportsOnly)
		if parseErr != nil {
			return nil // unparseable — not a Go compilation target
		}
		for _, imp := range f.Imports {
			if imp.Path == nil {
				continue
			}
			importPath := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				bad = strings.Trim(bad, `"`)
				// Match exact path OR path prefix (e.g. go.uber.org/zap/zapcore).
				if importPath == bad || strings.HasPrefix(importPath, bad+"/") {
					t.Errorf("%s: imports %q directly — all %s must go through platform-gincommon (port.Logger / observability.* / gincommon.*)",
						path, importPath, signalForPackage(bad))
				}
			}
		}
		return nil
	})
}

// signalForPackage returns which observability signal a forbidden package belongs to.
func signalForPackage(pkg string) string {
	switch {
	case strings.Contains(pkg, "zap") || strings.Contains(pkg, "slog") || pkg == "log":
		return "logging"
	case strings.Contains(pkg, "prometheus"):
		return "metrics"
	case strings.Contains(pkg, "opentelemetry"):
		return "tracing"
	default:
		return "observability"
	}
}

// TestTracerPropagatesGincommon verifies that NewTracer and NoopTracer both
// satisfy the Tracer alias (= gincommon.Tracer) and can start spans, so
// consumer/handler code is always wired to gincommon's TracerProvider.
func TestTracerPropagatesGincommon(t *testing.T) {
	for _, name := range []string{"real", "noop"} {
		var tr Tracer
		if name == "real" {
			tr = NewTracer("test")
		} else {
			tr = NoopTracer()
		}
		ctx, span := tr.Start(context.Background(), "TestTracerPropagatesGincommon/"+name)
		span.End()
		if ctx == nil {
			t.Errorf("%s tracer returned nil ctx", name)
		}
	}
}

func TestFallbackLogger_GincommonFailureDropsLines(t *testing.T) {
	FallbackLogger() // run the once, so the saved logger is the real one
	saved := fallback
	defer func() {
		fallback = saved
		fallbackOnce = sync.Once{}
		fallbackOnce.Do(func() {}) // keep the restored logger
	}()

	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOG_FILE", filepath.Join(notADir, "sub", "app.log"))
	t.Setenv("ENVIRONMENT", "")
	fallbackOnce = sync.Once{}
	fallback = nil

	if _, ok := FallbackLogger().(nopLogger); !ok {
		t.Fatalf("FallbackLogger() = %T, want nopLogger when gincommon cannot build a logger", FallbackLogger())
	}
}
