package observability

import (
	"errors"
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
