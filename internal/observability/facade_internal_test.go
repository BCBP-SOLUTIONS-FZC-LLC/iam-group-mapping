package observability

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
