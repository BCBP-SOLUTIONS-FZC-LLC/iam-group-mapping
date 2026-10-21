package auditlog_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/adapter/outbound/auditlog"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// newAuditServer starts an httptest.Server that responds with statusCode for
// every request and returns both the server and a function to capture the last
// request received.
func newAuditServer(t *testing.T, statusCode int) (*httptest.Server, *http.Request) {
	t.Helper()
	var last http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = *r
		w.WriteHeader(statusCode)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

func writeEntry(t *testing.T, c *auditlog.Client) error {
	t.Helper()
	return c.WriteGroupMappingEntry(
		context.Background(),
		uuid.New(),
		"config.group_mapping.department_roles.changed",
		uuid.NewString(),
		[]string{"grp-a", "grp-b"},
		time.Now(),
		http.Header{"Traceparent": []string{"00-abc-def-01"}},
	)
}

// TestNew_ReturnsNonNil verifies the constructor produces a usable client.
func TestNew_ReturnsNonNil(t *testing.T) {
	c := auditlog.New("https://audit.example.com", 5*time.Second)
	if c == nil {
		t.Fatal("New returned nil")
	}
}

// TestWriteGroupMappingEntry_200Success verifies a 200 response is treated as success.
func TestWriteGroupMappingEntry_200Success(t *testing.T) {
	srv, _ := newAuditServer(t, http.StatusOK)
	c := auditlog.New(srv.URL, 5*time.Second)
	if err := writeEntry(t, c); err != nil {
		t.Fatalf("200 must succeed, got %v", err)
	}
}

// TestWriteGroupMappingEntry_201Created verifies 201 is treated as success.
func TestWriteGroupMappingEntry_201Created(t *testing.T) {
	srv, _ := newAuditServer(t, http.StatusCreated)
	c := auditlog.New(srv.URL, 5*time.Second)
	if err := writeEntry(t, c); err != nil {
		t.Fatalf("201 must succeed, got %v", err)
	}
}

// TestWriteGroupMappingEntry_204NoContent verifies 204 is treated as success.
func TestWriteGroupMappingEntry_204NoContent(t *testing.T) {
	srv, _ := newAuditServer(t, http.StatusNoContent)
	c := auditlog.New(srv.URL, 5*time.Second)
	if err := writeEntry(t, c); err != nil {
		t.Fatalf("204 must succeed, got %v", err)
	}
}

// TestWriteGroupMappingEntry_429Transient verifies 429 returns a transient
// (non-permanent) error — caller can retry.
func TestWriteGroupMappingEntry_429Transient(t *testing.T) {
	srv, _ := newAuditServer(t, http.StatusTooManyRequests)
	c := auditlog.New(srv.URL, 5*time.Second)
	err := writeEntry(t, c)
	if err == nil {
		t.Fatal("429 must return an error")
	}
	if errors.Is(err, port.ErrAuditEntryRejected) {
		t.Fatalf("429 must be a transient error, not ErrAuditEntryRejected; got %v", err)
	}
}

// TestWriteGroupMappingEntry_500Transient verifies 500 returns a transient error.
func TestWriteGroupMappingEntry_500Transient(t *testing.T) {
	srv, _ := newAuditServer(t, http.StatusInternalServerError)
	c := auditlog.New(srv.URL, 5*time.Second)
	err := writeEntry(t, c)
	if err == nil {
		t.Fatal("500 must return an error")
	}
	if errors.Is(err, port.ErrAuditEntryRejected) {
		t.Fatalf("500 must be transient, not ErrAuditEntryRejected; got %v", err)
	}
}

// TestWriteGroupMappingEntry_400Permanent verifies a 4xx (other than 429)
// wraps ErrAuditEntryRejected — the caller must not retry.
func TestWriteGroupMappingEntry_400Permanent(t *testing.T) {
	srv, _ := newAuditServer(t, http.StatusBadRequest)
	c := auditlog.New(srv.URL, 5*time.Second)
	err := writeEntry(t, c)
	if err == nil {
		t.Fatal("400 must return an error")
	}
	if !errors.Is(err, port.ErrAuditEntryRejected) {
		t.Fatalf("400 must wrap ErrAuditEntryRejected; got %v", err)
	}
}

// TestWriteGroupMappingEntry_RejectionReason verifies a permanent rejection
// names AL-5's RFC 9457 errorCode and detail (decoded via
// problem.FromResponse), and falls back to a raw-body snippet for a
// non-problem body or a status-only note for an undecodable problem body.
func TestWriteGroupMappingEntry_RejectionReason(t *testing.T) {
	cases := []struct {
		name, contentType, body, want string
	}{
		{"problem", "application/problem+json", `{"type":"https://errors.company.com/audit-log/invalid-entry","title":"Invalid Entry","status":422,"detail":"entry_type is not registered.","errorCode":"INVALID_ENTRY"}`, "AL-5 status 422 INVALID_ENTRY: entry_type is not registered."},
		{"plain", "text/plain", "  nope  ", "AL-5 status 422: nope"},
		{"malformed problem", "application/problem+json", "{", "AL-5 status 422 (undecodable problem body)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			err := writeEntry(t, auditlog.New(srv.URL, 5*time.Second))
			if !errors.Is(err, port.ErrAuditEntryRejected) {
				t.Fatalf("422 must wrap ErrAuditEntryRejected; got %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

// TestWriteGroupMappingEntry_PropHeadersForwarded verifies that the caller's
// propagation headers (traceparent, x-request-id) are copied into the request.
func TestWriteGroupMappingEntry_PropHeadersForwarded(t *testing.T) {
	var capturedReq *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedReq = r.Clone(r.Context())
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	c := auditlog.New(srv.URL, 5*time.Second)
	propHeaders := http.Header{
		"Traceparent":  []string{"00-trace-span-01"},
		"X-Request-Id": []string{"req-xyz"},
	}
	tenantID := uuid.New()
	err := c.WriteGroupMappingEntry(
		context.Background(),
		tenantID,
		"config.group_mapping.department_roles.changed",
		uuid.NewString(),
		[]string{"grp"},
		time.Now(),
		propHeaders,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capturedReq == nil {
		t.Fatal("no request received by server")
	}
	if got := capturedReq.Header.Get("Traceparent"); got != "00-trace-span-01" {
		t.Errorf("Traceparent = %q, want %q", got, "00-trace-span-01")
	}
	if got := capturedReq.Header.Get("X-Request-Id"); got != "req-xyz" {
		t.Errorf("X-Request-Id = %q, want %q", got, "req-xyz")
	}
}

// TestWriteGroupMappingEntry_RequestBody verifies the JSON body contains the
// expected fields.
func TestWriteGroupMappingEntry_RequestBody(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var readErr error
		body, readErr = io.ReadAll(r.Body)
		if readErr != nil {
			t.Errorf("read body: %v", readErr)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	tenantID := uuid.New()
	actorID := uuid.NewString()
	c := auditlog.New(srv.URL, 5*time.Second)
	err := c.WriteGroupMappingEntry(
		context.Background(),
		tenantID,
		"config.group_mapping.departments.changed",
		actorID,
		[]string{"grp-a"},
		time.Now(),
		http.Header{},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("body is not valid JSON: %v", err)
	}
	if parsed["tenant_id"] != tenantID.String() {
		t.Errorf("tenant_id = %v, want %v", parsed["tenant_id"], tenantID)
	}
	if parsed["entry_type"] != "config.group_mapping.departments.changed" {
		t.Errorf("entry_type = %v", parsed["entry_type"])
	}
	if parsed["action"] != "update" {
		t.Errorf("action = %v, want \"update\"", parsed["action"])
	}
	if parsed["source_event_type"] != "GroupMappingChanged" {
		t.Errorf("source_event_type = %v, want \"GroupMappingChanged\"", parsed["source_event_type"])
	}
	actor, _ := parsed["actor"].(map[string]any)
	if actor["id"] != actorID {
		t.Errorf("actor.id = %v, want %v", actor["id"], actorID)
	}
}

// TestWriteGroupMappingEntry_IdempotencyKeyStable verifies that two calls with
// the same inputs produce the same Idempotency-Key header.
func TestWriteGroupMappingEntry_IdempotencyKeyStable(t *testing.T) {
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	c := auditlog.New(srv.URL, 5*time.Second)
	tenantID := uuid.New()
	entryType := "config.group_mapping.tenant_roles.changed"
	ts := time.Now().UTC().Truncate(time.Nanosecond)

	for i := 0; i < 2; i++ {
		err := c.WriteGroupMappingEntry(
			context.Background(), tenantID, entryType, uuid.NewString(),
			[]string{"grp"}, ts, http.Header{},
		)
		if err != nil {
			t.Fatalf("call %d: unexpected error: %v", i, err)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(keys))
	}
	if keys[0] != keys[1] {
		t.Errorf("Idempotency-Key not stable: %q vs %q", keys[0], keys[1])
	}
	if !strings.Contains(keys[0], "-") {
		t.Errorf("Idempotency-Key %q does not look like a UUID", keys[0])
	}
}

// TestWriteGroupMappingEntry_NetworkError verifies a connection-refused error
// is returned as a transient error.
func TestWriteGroupMappingEntry_NetworkError(t *testing.T) {
	// Point at a port that is not listening.
	c := auditlog.New("http://127.0.0.1:1", 500*time.Millisecond)
	err := writeEntry(t, c)
	if err == nil {
		t.Fatal("network error must return an error")
	}
	if errors.Is(err, port.ErrAuditEntryRejected) {
		t.Fatalf("network error must be transient, not ErrAuditEntryRejected; got %v", err)
	}
}
