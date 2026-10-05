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
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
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
type auditRequest struct {
	TenantID      string          `json:"tenant_id"`
	EntryType     string          `json:"entry_type"`
	Actor         auditActor      `json:"actor"`
	SourceService string          `json:"source_service"`
	OccurredAt    time.Time       `json:"occurred_at"`
	Metadata      json.RawMessage `json:"metadata,omitempty"`
}

type auditActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// WriteGroupMappingEntry implements port.AuditLogClient. It POSTs one
// audit entry to AL-5 for a successful reconcile PUT.
func (c *Client) WriteGroupMappingEntry(ctx context.Context, tenantID uuid.UUID, entryType, actorID string, groupNames []string, occurredAt time.Time) error {
	idempotencyKey := auditKey(tenantID, entryType, occurredAt)

	meta, _ := json.Marshal(map[string]any{ //nolint:errcheck // plain map, always marshallable
		"group_names":   groupNames,
		"mapping_count": len(groupNames),
	})

	entry := auditRequest{
		TenantID:      tenantID.String(),
		EntryType:     entryType,
		Actor:         auditActor{Type: "user", ID: actorID},
		SourceService: sourceService,
		OccurredAt:    occurredAt.UTC(),
		Metadata:      json.RawMessage(meta),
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
	// Propagate W3C traceparent so the AL-5 span joins the caller's trace,
	// same pattern as catalogclient (no otelhttp.Transport — tracing goes
	// through platform-gincommon per the observability-through-gincommon rule).
	observability.InjectTraceContext(ctx, req.Header)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("auditlog: AL-5 request: %w", err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			// best-effort close; the response has already been read
			_ = closeErr
		}
	}()

	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return fmt.Errorf("auditlog: AL-5 unavailable (status %d)", resp.StatusCode)
	default:
		snippet, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		if err != nil {
			snippet = nil
		}
		return fmt.Errorf("%w: AL-5 status %d: %s", port.ErrAuditEntryRejected, resp.StatusCode, bytes.TrimSpace(snippet))
	}
}

// auditKey builds the AL-5 Idempotency-Key for one reconcile event
// (UUIDv5 over namespace + tenant + entryType + occurred_at millis).
// occurredAt precision must be sub-second so concurrent writes to the same
// table within the same second still get distinct keys.
func auditKey(tenantID uuid.UUID, entryType string, occurredAt time.Time) uuid.UUID {
	return uuid.NewSHA1(auditNamespace,
		fmt.Appendf(nil, "%s:%s:%d", tenantID, entryType, occurredAt.UTC().UnixMilli()))
}
