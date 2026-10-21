package http_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	httpadapter "github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/http"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
)

// recordingLogger is a port.Logger that keeps every line it is given.
type recordingLogger struct {
	mu    sync.Mutex
	lines []loggedLine
}

type loggedLine struct {
	level, msg string
	fields     map[string]any
}

func (l *recordingLogger) add(level, msg string, fields map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, loggedLine{level, msg, fields})
}

func (l *recordingLogger) Debug(msg string, f map[string]any) { l.add("debug", msg, f) }
func (l *recordingLogger) Info(msg string, f map[string]any)  { l.add("info", msg, f) }
func (l *recordingLogger) Warn(msg string, f map[string]any)  { l.add("warn", msg, f) }
func (l *recordingLogger) Error(msg string, f map[string]any) { l.add("error", msg, f) }

func (l *recordingLogger) find(msg string) (loggedLine, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if line.msg == msg {
			return line, true
		}
	}
	return loggedLine{}, false
}

// A concurrent-write conflict answers 409 mapping_conflict, and the log
// line carries the underlying cause (e.g. the SQLSTATE-bearing driver
// error), never the client-facing message.
func TestPutDeptRoleMappings_ConflictIs409AndLogsCause(t *testing.T) {
	logger := &recordingLogger{}
	svc := &fakeService{err: domain.WithCause(domain.ErrCodeConflict, "mapping conflict", errors.New("SQLSTATE 23505"))}
	router := httpadapter.NewRouter(svc, fakePinger{}, fakePinger{}, fakePinger{}, logger, nooptrace.NewTracerProvider().Tracer("test"), nil, "test-version", httpadapter.DocsConfig{Environment: "test"}, nil)
	tenantID := uuid.New()

	rec := doRequest(t, bothListeners(router), http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles",
		httpadapter.DeptRoleMappingListRequest{Mappings: []httpadapter.DeptRoleMappingInput{{KeycloakGroupName: "reviewers", RoleCode: "approver"}}},
		tenantID, "tenant_admin")
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp gincommonErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error response: %v", err)
	}
	if errResp.ErrorCode != "MAPPING_CONFLICT" {
		t.Fatalf("expected MAPPING_CONFLICT, got %q", errResp.ErrorCode)
	}
	line, ok := logger.find("request rejected: concurrent write")
	if !ok {
		t.Fatalf("expected a concurrent-write log line, got %+v", logger.lines)
	}
	if line.level != "info" || line.fields["cause"] != "SQLSTATE 23505" || line.fields["code"] != domain.ErrCodeConflict {
		t.Fatalf("unexpected log line %+v; want info with the underlying cause", line)
	}
}

// A PUT with no body at all is not a Content-Type violation (there is no
// body to mistype): it passes requireJSONContentType and the handler
// rejects it as 400 VALIDATION_FAILED (gincommon.ShouldBindJSON), not 415.
func TestPutDeptRoleMappings_EmptyBodyIsValidationFailedNot415(t *testing.T) {
	handler := newTestRouter(t, &fakeService{})
	tenantID := uuid.New()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/tenants/"+tenantID.String()+"/group-mappings/department-roles", http.NoBody)
	req.Header.Set("X-User-Id", uuid.NewString())
	req.Header.Set("X-Tenant-Id", tenantID.String())
	req.Header.Set("X-Tenant-Roles", "tenant_admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an empty body, got %d: %s", rec.Code, rec.Body.String())
	}
	var errResp gincommonErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("unmarshal error response: %v", err)
	}
	if errResp.ErrorCode != "VALIDATION_FAILED" {
		t.Fatalf("expected VALIDATION_FAILED, got %q", errResp.ErrorCode)
	}
}
