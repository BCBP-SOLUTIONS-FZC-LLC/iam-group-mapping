// Package auditlog implements port.AuditLogClient: this service's outbound
// HTTP dependency on Audit Log's AL-5 direct-write ingest
// (POST /api/v1/internal/audit-entries). Every call is best-effort; the
// caller fires a goroutine and does not inspect the result, so an Audit Log
// outage never delays or rolls back a mapping write.
//
// Three entry types are registered in the audit-log taxonomy (all security_3y,
// directWrite: true):
//   - config.group_mapping.department_roles.changed  (GM-2 PUT)
//   - config.group_mapping.departments.changed       (GM-4 PUT)
//   - config.group_mapping.tenant_roles.changed      (GM-5 PUT)
package auditlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-gincommon/v2/pkg/problem"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// auditLogPath is the AL-5 direct-write endpoint path.
const auditLogPath = "/api/v1/internal/audit-entries"

// sourceService is the value of source_service in every entry this service
// writes (Audit LLD §5.4).
const sourceService = "iam-group-mapping"

// auditNamespace roots every AL-5 Idempotency-Key this service mints
// (UUIDv5, Audit LLD §18.2).
var auditNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:bcbp:iam-group-mapping:audit"))

// maxErrorBody is the maximum bytes read from an AL-5 error body, for logging.
const maxErrorBody = 512

// Client implements port.AuditLogClient against the Audit Log service.
type Client struct {
	baseURL string
	http    *http.Client
}

var _ port.AuditLogClient = (*Client)(nil)

// New constructs a Client calling the Audit Log's internal API at baseURL.
// timeout bounds each individual AL-5 request.
func New(baseURL string, timeout time.Duration) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: timeout},
	}
}

// auditRequest is the AL-5 request body shape (Audit LLD §7.6.1, §5.4).
// action and source_event_type are required non-empty strings validated by
// BuildDirectWriteEntry in iam-audit-log (entry.go:90-95); omitting either
// returns 400 which the client treats as ErrAuditEntryRejected (permanent).
type auditRequest struct {
	TenantID        string          `json:"tenant_id"`
	EntryType       string          `json:"entry_type"`
	Action          string          `json:"action"`
	SourceEventType string          `json:"source_event_type"`
	Actor           auditActor      `json:"actor"`
	SourceService   string          `json:"source_service"`
	OccurredAt      time.Time       `json:"occurred_at"`
	Metadata        json.RawMessage `json:"metadata,omitempty"`
}

type auditActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// WriteGroupMappingEntry implements port.AuditLogClient. It POSTs one
// audit entry to AL-5 for a successful reconcile PUT.
func (c *Client) WriteGroupMappingEntry(ctx context.Context, tenantID uuid.UUID, entryType, actorID string, groupNames []string, occurredAt time.Time, propHeaders http.Header) error {
	idempotencyKey := auditKey(tenantID, entryType, occurredAt)

	meta, _ := json.Marshal(map[string]any{ //nolint:errcheck // plain map, always marshallable
		"group_names":   groupNames,
		"mapping_count": len(groupNames),
	})

	entry := auditRequest{
		TenantID:        tenantID.String(),
		EntryType:       entryType,
		Action:          "update",
		SourceEventType: "GroupMappingChanged",
		Actor:           auditActor{Type: "user", ID: actorID},
		SourceService:   sourceService,
		OccurredAt:      occurredAt.UTC(),
		Metadata:        json.RawMessage(meta),
	}

	body, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("%w: encode entry: %v", port.ErrAuditEntryRejected, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+auditLogPath, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: build request: %v", port.ErrAuditEntryRejected, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey.String())
	// AL-5 is mTLS-only; x-tenant-roles: iam-system is the role claim the
	// Audit Log's ProtectedMiddlewares expects for direct-write callers.
	req.Header.Set("x-user-id", actorID)
	req.Header.Set("x-tenant-id", tenantID.String())
	req.Header.Set("x-tenant-roles", "iam-system")
	// Copy pre-built propagation headers (traceparent + x-request-id) captured
	// synchronously by the caller before its OTel span ended. This avoids
	// injecting from a potentially-stale context and ensures x-request-id
	// reaches AL-5 for log correlation (same pattern as catalogclient).
	for k, vs := range propHeaders {
		for _, v := range vs {
			req.Header.Add(k, v) // Add preserves multi-value headers (e.g. tracestate)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("auditlog: AL-5 request: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body) //nolint:errcheck // drain so TCP conn can be reused
		_ = resp.Body.Close()                 //nolint:errcheck // best-effort; body already drained above
	}()

	switch {
	case resp.StatusCode == http.StatusOK ||
		resp.StatusCode == http.StatusCreated ||
		resp.StatusCode == http.StatusNoContent:
		// 200 = replay, 201 = new entry, 204 = no-content success variant.
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("auditlog: AL-5 unavailable (status %d)", resp.StatusCode)
	default:
		return fmt.Errorf("%w: %s", port.ErrAuditEntryRejected, rejectionReason(resp))
	}
}

// rejectionReason describes a permanent AL-5 rejection for logs. AL-5
// answers errors as RFC 9457 problems, so the reason is its UPPER_SNAKE
// errorCode and detail (problem.FromResponse); a non-problem body falls back
// to a bounded snippet of the raw body.
func rejectionReason(resp *http.Response) string {
	p, err := problem.FromResponse(resp)
	if err == nil {
		return fmt.Sprintf("AL-5 status %d %s: %s", resp.StatusCode, p.ErrorCode, p.Detail)
	}
	if !errors.Is(err, problem.ErrNotProblem) {
		return fmt.Sprintf("AL-5 status %d (undecodable problem body)", resp.StatusCode)
	}
	// A read error just shortens the snippet; the status is the signal.
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody)) //nolint:errcheck // best-effort log snippet
	return fmt.Sprintf("AL-5 status %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
}

// auditKey builds the AL-5 Idempotency-Key for one reconcile event
// (UUIDv5 over namespace + tenant + entryType + occurred_at nanoseconds).
// UnixNano precision makes same-millisecond collisions from concurrent writes
// to the same tenant+table effectively impossible.
func auditKey(tenantID uuid.UUID, entryType string, occurredAt time.Time) uuid.UUID {
	return uuid.NewSHA1(auditNamespace,
		fmt.Appendf(nil, "%s:%s:%d", tenantID, entryType, occurredAt.UTC().UnixNano()))
}
