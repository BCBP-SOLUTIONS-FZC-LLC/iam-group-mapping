package http

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// recordingAuditClient records WriteGroupMappingEntry calls and signals completion.
type recordingAuditClient struct {
	mu    sync.Mutex
	calls int
	err   error
	done  chan struct{}
}

func newRecordingClient(err error) *recordingAuditClient {
	return &recordingAuditClient{err: err, done: make(chan struct{}, 1)}
}

func (r *recordingAuditClient) WriteGroupMappingEntry(_ context.Context, _ uuid.UUID, _, _ string, _ []string, _ time.Time, _ http.Header) error {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	select {
	case r.done <- struct{}{}:
	default:
	}
	return r.err
}

// waitForWrite waits up to 500ms for the goroutine to call WriteGroupMappingEntry.
func (r *recordingAuditClient) waitForWrite(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("audit write goroutine did not complete within 500ms")
	}
}

// nopLoggerForAudit satisfies port.Logger without producing output.
type nopLoggerForAudit struct{}

func (nopLoggerForAudit) Debug(string, map[string]any) {}
func (nopLoggerForAudit) Info(string, map[string]any)  {}
func (nopLoggerForAudit) Warn(string, map[string]any)  {}
func (nopLoggerForAudit) Error(string, map[string]any) {}

// buildHandlers constructs a minimal handlers value for audit-write tests.
// Metrics are intentionally nil to avoid a race with gincommon's process-wide
// identity initialisation (other internal http tests may have already called
// ObservabilityMiddlewares with a different version string).
func buildHandlers(t *testing.T, client port.AuditLogClient) *handlers {
	t.Helper()
	var auditSem chan struct{}
	if client != nil {
		auditSem = make(chan struct{}, auditWorkerCap)
	}
	return &handlers{
		tracer:      nooptrace.NewTracerProvider().Tracer("test"),
		logger:      observability.NewSlogStyleLogger(nopLoggerForAudit{}),
		metrics:     nil, // nil is safe; every RecordAuditWriteFailure call is guarded
		auditClient: client,
		auditSem:    auditSem,
	}
}

// TestAuditWrite_NilClientIsNoop verifies that a nil audit client makes
// auditGroupMappingWrite return immediately without panicking.
func TestAuditWrite_NilClientIsNoop(t *testing.T) {
	h := buildHandlers(t, nil)
	h.auditGroupMappingWrite(context.Background(), uuid.New(),
		"config.group_mapping.department_roles.changed", uuid.NewString(), []string{"grp"})
}

// TestAuditWrite_InvalidActorIDIsDropped verifies that a non-UUID actorID is
// dropped and WriteGroupMappingEntry is never called.
func TestAuditWrite_InvalidActorIDIsDropped(t *testing.T) {
	client := newRecordingClient(nil)
	h := buildHandlers(t, client)
	h.auditGroupMappingWrite(context.Background(), uuid.New(),
		"config.group_mapping.department_roles.changed", "not-a-uuid", []string{"grp"})

	select {
	case <-client.done:
		t.Fatal("WriteGroupMappingEntry must not be called for a non-UUID actorID")
	case <-time.After(50 * time.Millisecond):
	}
}

// TestAuditWrite_SemaphoreCapDrops verifies that writes are dropped (not queued)
// when the goroutine cap is reached.
func TestAuditWrite_SemaphoreCapDrops(t *testing.T) {
	client := newRecordingClient(nil)
	h := buildHandlers(t, client)

	// Fill the semaphore so the next write is immediately dropped.
	for i := 0; i < auditWorkerCap; i++ {
		h.auditSem <- struct{}{}
	}
	h.auditGroupMappingWrite(context.Background(), uuid.New(),
		"config.group_mapping.department_roles.changed", uuid.NewString(), []string{"grp"})

	select {
	case <-client.done:
		t.Fatal("WriteGroupMappingEntry must not be called when the semaphore is full")
	case <-time.After(50 * time.Millisecond):
	}
	// Drain the semaphore to leave state clean.
	for i := 0; i < auditWorkerCap; i++ {
		<-h.auditSem
	}
}

// TestAuditWrite_HappyPath verifies that a valid actorID dispatches the
// goroutine and WriteGroupMappingEntry is called exactly once.
func TestAuditWrite_HappyPath(t *testing.T) {
	client := newRecordingClient(nil)
	h := buildHandlers(t, client)
	h.auditGroupMappingWrite(context.Background(), uuid.New(),
		"config.group_mapping.department_roles.changed", uuid.NewString(), []string{"grp-a", "grp-b"})

	client.waitForWrite(t)
	client.mu.Lock()
	calls := client.calls
	client.mu.Unlock()
	if calls != 1 {
		t.Fatalf("WriteGroupMappingEntry calls = %d, want 1", calls)
	}
}

// TestAuditWrite_WriteErrorIsLogged verifies that a WriteGroupMappingEntry
// error does not propagate (best-effort) and the goroutine completes cleanly.
func TestAuditWrite_WriteErrorIsLogged(t *testing.T) {
	client := newRecordingClient(port.ErrAuditEntryRejected)
	h := buildHandlers(t, client)
	h.auditGroupMappingWrite(context.Background(), uuid.New(),
		"config.group_mapping.department_roles.changed", uuid.NewString(), []string{"grp"})

	// Wait for the goroutine — if it panicked, waitForWrite times out.
	client.waitForWrite(t)
	client.mu.Lock()
	calls := client.calls
	client.mu.Unlock()
	if calls != 1 {
		t.Fatalf("WriteGroupMappingEntry calls = %d, want 1", calls)
	}
}
