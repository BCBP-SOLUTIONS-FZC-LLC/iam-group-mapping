package port

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// ErrAuditEntryRejected marks a permanent AL-5 rejection (a 4xx other than
// 429). The caller should not retry; the entry is lost. Every other
// AuditLogClient error is transient.
var ErrAuditEntryRejected = errors.New("audit entry rejected by audit log")

// AuditLogClient is this service's outbound port for AL-5 direct-write
// ingest (POST /api/v1/internal/audit-entries). Every call is best-effort:
// AL-5 failures must not roll back or delay a mapping write.
type AuditLogClient interface {
	// WriteGroupMappingEntry records a successful PUT reconcile in the
	// audit log. entryType is one of the three registered taxonomy values.
	// actorID is the reconciling user's id (from x-user-id). groupNames is
	// the desired set after reconcile. occurredAt is the wall-clock commit
	// time. propHeaders carries pre-built W3C traceparent and x-request-id
	// headers, captured synchronously before the caller's OTel span ends.
	// A nil error means the entry was accepted (201/200) or a no-content success.
	WriteGroupMappingEntry(ctx context.Context, tenantID uuid.UUID, entryType, actorID string, groupNames []string, occurredAt time.Time, propHeaders http.Header) error
}
