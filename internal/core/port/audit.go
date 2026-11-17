package port

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// AL-5 entry types this service emits (Audit Log taxonomy, security_3y).
// config.group_mapping.purged is producer-restricted to iam-group-mapping:
// AUDIT_SOURCE_SERVICE must stay iam-group-mapping.
const (
	AuditEntryDeptRolesChanged   = "config.group_mapping.department_roles.changed" // GM-2
	AuditEntryDeptsChanged       = "config.group_mapping.departments.changed"      // GM-4
	AuditEntryTenantRolesChanged = "config.group_mapping.tenant_roles.changed"     // GM-5
	AuditEntryPurged             = "config.group_mapping.purged"                   // TenantMembershipsPurged cascade
)

// AuditEntryTypes lists every type above; a test checks it against Audit
// Log's taxonomy (audittest.RequireKnownTypes).
var AuditEntryTypes = []string{
	AuditEntryDeptRolesChanged,
	AuditEntryDeptsChanged,
	AuditEntryTenantRolesChanged,
	AuditEntryPurged,
}

// Source event types, stored verbatim by Audit Log and frozen.
const (
	AuditSourceEventGroupMappingChanged = "GroupMappingChanged"
	AuditSourceEventGroupMappingsPurged = "GroupMappingsPurged"
)

// AuditRecord is the Audit Log (AL-5) entry a write records in its own
// transaction. The service builds it and attaches it to the context
// (WithAuditRecord); the repository that runs the write's tenant-scoped
// transaction enqueues it into platform-audit's outbox
// (pending_audit_entries) on that same transaction, so the entry exists if
// and only if the write commits (PA-INV-3). Delivery to iam-audit-log is
// the outbox runner's job: an Audit Log outage never fails or slows a
// write (AUDIT-CALLER-1).
//
// The repository fills what only the transaction knows: the tenant, the
// idempotency key (a reconcile id minted inside the transaction, or
// KeyParts), OccurredAt when zero, and the purge's per-table row counts.
type AuditRecord struct {
	EntryType       string
	Action          string // update | delete
	SourceEventType string
	// ActorUserID is the reconciling user's IdP subject (a UUID). An empty
	// or non-UUID value fails the library's validation: the entry is skipped
	// and counted (platform_audit_invalid_entries_total{reason="actor"}),
	// never silently attributed to the system.
	ActorUserID string
	// SystemActor records the change as the IAM system's (iam_system, …00a1)
	// instead of a user's: event-driven changes only. ActorUserID is ignored.
	SystemActor bool
	// OccurredAt is the business time of the change. Zero: taken inside
	// the transaction. Event-driven changes set it from the event, so a
	// redelivery replays the same entry instead of creating a second.
	OccurredAt time.Time
	// KeyParts, when set, is the natural key of the change (e.g. the
	// triggering event id). Nil: a reconcile id minted inside the
	// transaction, so each committed reconcile has exactly one key.
	KeyParts []string
	// Metadata carries ids, counts and group names only — never personal
	// data (a user is only ever the actor).
	Metadata map[string]any
}

type auditRecordKey struct{}

// WithAuditRecord attaches rec to ctx for the repository write that ctx is
// passed to.
func WithAuditRecord(ctx context.Context, rec AuditRecord) context.Context {
	return context.WithValue(ctx, auditRecordKey{}, rec)
}

// AuditRecordFromContext returns the record attached by WithAuditRecord.
func AuditRecordFromContext(ctx context.Context) (AuditRecord, bool) {
	rec, ok := ctx.Value(auditRecordKey{}).(AuditRecord)
	return rec, ok
}

// PurgeEvent identifies the TenantMembershipsPurged event a cascade runs
// for: the audit entry's key comes from ID and its occurred_at from
// OccurredAt (the envelope's time).
type PurgeEvent struct {
	ID         uuid.UUID
	OccurredAt time.Time
}
