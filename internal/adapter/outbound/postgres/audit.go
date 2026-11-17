package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audit"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/auditoutbox"
	pgcommon "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-pgcommon/v2/pkg/pgcommon"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

// AuditTargetTenant is the AL-5 target type of every entry this service
// writes: a group-mapping change is a change to the tenant's configuration.
const AuditTargetTenant = "tenant"

// Auditor enqueues the port.AuditRecord a write carries on its context into
// platform-audit's outbox (pending_audit_entries), on the write's own
// tenant-scoped transaction: the entry exists if and only if the write
// commits (PA-INV-3), and auditoutbox.Runner delivers it to Audit Log's
// AL-5 afterwards. A nil *Auditor records nothing (tests that exercise the
// repositories alone).
type Auditor struct {
	enq              *auditoutbox.Enqueuer
	maxMetadataBytes int
}

// NewAuditor wraps enq. maxMetadataBytes is AUDIT_MAX_METADATA_BYTES (the
// Enqueuer's limit); 0 means audit.DefaultMaxMetadataBytes.
func NewAuditor(enq *auditoutbox.Enqueuer, maxMetadataBytes int) *Auditor {
	if maxMetadataBytes <= 0 {
		maxMetadataBytes = audit.DefaultMaxMetadataBytes
	}
	return &Auditor{enq: enq, maxMetadataBytes: maxMetadataBytes}
}

// record enqueues the AuditRecord on ctx, if any, for tenantID on tx. extra
// is merged into its metadata (what only the transaction knows, e.g. the
// purge's row counts).
//
// The key is the record's KeyParts, or entry type + tenant + a reconcile id
// minted here, inside the transaction: a retried transaction (40001/40P01,
// withTenantTx) rolled the earlier attempt's row back, so each committed
// reconcile has exactly one key (platform-audit LLD §18.4). Keys are
// NewKeyStrict, the library's form for new call sites (LLD §5.3): parts are
// length-prefixed, so distinct part lists never share a key. Guide §5.4
// writes NewKey; this service never shipped a key, so it uses the strict
// form from its first release and must keep it. OccurredAt, when
// the record leaves it zero, is likewise taken inside the transaction.
//
// Only a database error on tx is returned. An entry that fails the
// library's validation (e.g. a non-UUID actor) is logged, counted in
// platform_audit_invalid_entries_total and skipped, so it never rolls the
// write back (PA-INV-1).
func (a *Auditor) record(ctx context.Context, tx pgcommon.Tx, tenantID uuid.UUID, extra map[string]any) error {
	rec, ok := port.AuditRecordFromContext(ctx)
	if !ok || a == nil {
		return nil
	}
	entry, err := a.entry(rec, tenantID, extra)
	if err != nil {
		return err
	}
	parts := rec.KeyParts
	if parts == nil {
		parts = []string{rec.EntryType, tenantID.String(), uuid.NewString()}
	}
	if err := a.enq.Enqueue(ctx, tx, entry, a.enq.NewKeyStrict(parts...)); err != nil {
		return fmt.Errorf("enqueue %s audit entry: %w", rec.EntryType, err)
	}
	return nil
}

func (a *Auditor) entry(rec port.AuditRecord, tenantID uuid.UUID, extra map[string]any) (audit.Entry, error) {
	occurredAt := rec.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	actor := audit.Actor{Type: audit.ActorUser, ID: rec.ActorUserID}
	if rec.SystemActor {
		actor = audit.SystemActor()
	}
	md := make(map[string]any, len(rec.Metadata)+len(extra))
	maps.Copy(md, rec.Metadata)
	maps.Copy(md, extra)
	raw, err := a.fitMetadata(md)
	if err != nil {
		return audit.Entry{}, fmt.Errorf("encode %s audit metadata: %w", rec.EntryType, err)
	}
	return audit.Entry{
		TenantID:        tenantID,
		EntryType:       rec.EntryType,
		Action:          rec.Action,
		Actor:           actor,
		Target:          &audit.Target{Type: AuditTargetTenant, ID: tenantID.String()},
		OccurredAt:      occurredAt,
		SourceEventType: rec.SourceEventType,
		Metadata:        raw,
	}, nil
}

// fitMetadata encodes md within the metadata limit. A PUT may name up to
// MAX_MAPPINGS groups of up to 255 characters, far past Audit Log's 8 KiB,
// and an oversized entry would be dropped as invalid — losing the record of
// the write. So group_names is cut to the longest prefix that fits, and
// group_names_truncated is set; mapping_count still carries the untruncated
// number of distinct names.
func (a *Auditor) fitMetadata(md map[string]any) (json.RawMessage, error) {
	raw, err := audit.Metadata(md)
	if err != nil || len(raw) <= a.maxMetadataBytes {
		return raw, err
	}
	names, ok := md["group_names"].([]string)
	if !ok {
		return raw, nil // not ours to trim; the Enqueuer counts it as invalid
	}
	trimmed := maps.Clone(md)
	trimmed["group_names_truncated"] = true
	encode := func(n int) (json.RawMessage, error) {
		trimmed["group_names"] = names[:n]
		return audit.Metadata(trimmed)
	}
	// Largest n whose encoding fits: sizes grow with n, so binary search.
	// md encoded above, so a prefix of its names cannot fail to encode.
	lo, hi := 0, len(names)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if b, encErr := encode(mid); encErr == nil && len(b) <= a.maxMetadataBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return encode(lo)
}
