package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-audit/pkg/audit"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
)

func TestNewAuditor_DefaultsTheMetadataLimit(t *testing.T) {
	if a := NewAuditor(nil, 0); a.maxMetadataBytes != audit.DefaultMaxMetadataBytes {
		t.Fatalf("got %d", a.maxMetadataBytes)
	}
	if a := NewAuditor(nil, 100); a.maxMetadataBytes != 100 {
		t.Fatalf("got %d", a.maxMetadataBytes)
	}
}

func TestAuditor_RecordWithoutRecordOrAuditorIsANoop(t *testing.T) {
	var nilAuditor *Auditor
	ctx := port.WithAuditRecord(context.Background(), port.AuditRecord{EntryType: port.AuditEntryPurged})
	if err := nilAuditor.record(ctx, nil, uuid.New(), nil); err != nil {
		t.Fatalf("nil auditor: %v", err)
	}
	if err := NewAuditor(nil, 0).record(context.Background(), nil, uuid.New(), nil); err != nil {
		t.Fatalf("no record: %v", err)
	}
	// An entry that cannot be built fails before the transaction is used.
	bad := port.WithAuditRecord(context.Background(), port.AuditRecord{Metadata: map[string]any{"bad": make(chan int)}})
	if err := NewAuditor(nil, 0).record(bad, nil, uuid.New(), nil); err == nil {
		t.Fatal("expected a metadata encoding error")
	}
}

func TestAuditor_Entry(t *testing.T) {
	a := NewAuditor(nil, 0)
	tenantID := uuid.New()
	user := uuid.NewString()

	before := time.Now()
	e, err := a.entry(port.AuditRecord{
		EntryType: port.AuditEntryDeptsChanged, Action: "update", SourceEventType: port.AuditSourceEventGroupMappingChanged,
		ActorUserID: user, Metadata: map[string]any{"group_names": []string{"a"}, "mapping_count": 1},
	}, tenantID, map[string]any{"extra": 2})
	if err != nil {
		t.Fatal(err)
	}
	if e.Actor != (audit.Actor{Type: audit.ActorUser, ID: user}) || e.TenantID != tenantID ||
		e.Target == nil || *e.Target != (audit.Target{Type: AuditTargetTenant, ID: tenantID.String()}) {
		t.Fatalf("unexpected entry %+v", e)
	}
	if e.OccurredAt.Before(before) || e.OccurredAt.After(time.Now()) {
		t.Fatalf("zero OccurredAt must default to now, got %s", e.OccurredAt)
	}
	var md map[string]any
	if jsonErr := json.Unmarshal(e.Metadata, &md); jsonErr != nil || md["extra"] != float64(2) || md["mapping_count"] != float64(1) {
		t.Fatalf("metadata %s (%v)", e.Metadata, jsonErr)
	}

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e, err = a.entry(port.AuditRecord{EntryType: port.AuditEntryPurged, OccurredAt: at, SystemActor: true}, tenantID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.Actor != audit.SystemActor() || !e.OccurredAt.Equal(at) {
		t.Fatalf("SystemActor means iam_system and a given time is kept: %+v", e)
	}
	// A user write without a user is not the system's: it stays a user actor
	// with no id, which the Enqueuer rejects and counts.
	e, err = a.entry(port.AuditRecord{EntryType: port.AuditEntryDeptsChanged}, tenantID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.Actor != (audit.Actor{Type: audit.ActorUser}) {
		t.Fatalf("an empty user must not become the system actor: %+v", e.Actor)
	}

	if _, err := a.entry(port.AuditRecord{Metadata: map[string]any{"bad": make(chan int)}}, tenantID, nil); err == nil {
		t.Fatal("expected an encoding error")
	}
}

func TestAuditor_FitMetadata(t *testing.T) {
	a := NewAuditor(nil, 200)

	small := map[string]any{"group_names": []string{"a", "b"}, "mapping_count": 2}
	raw, err := a.fitMetadata(small)
	if err != nil || strings.Contains(string(raw), "truncated") {
		t.Fatalf("under the limit is unchanged: %s (%v)", raw, err)
	}

	names := make([]string, 50)
	for i := range names {
		names[i] = strings.Repeat("x", 20)
	}
	raw, err = a.fitMetadata(map[string]any{"group_names": names, "mapping_count": len(names)})
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 200 {
		t.Fatalf("truncated metadata is %d bytes", len(raw))
	}
	var md struct {
		Names     []string `json:"group_names"`
		Count     int      `json:"mapping_count"`
		Truncated bool     `json:"group_names_truncated"`
	}
	if jsonErr := json.Unmarshal(raw, &md); jsonErr != nil {
		t.Fatal(jsonErr)
	}
	if !md.Truncated || md.Count != 50 || len(md.Names) == 0 || len(md.Names) >= 50 {
		t.Fatalf("unexpected truncation %+v", md)
	}
	// The longest prefix that fits: one more name would not.
	md.Names = names[:len(md.Names)+1]
	if b, _ := json.Marshal(map[string]any{"group_names": md.Names, "mapping_count": 50, "group_names_truncated": true}); len(b) <= 200 {
		t.Fatalf("kept %d names but %d would fit", len(md.Names)-1, len(md.Names))
	}

	// Oversized without group_names: left to the Enqueuer to reject.
	big := map[string]any{"other": strings.Repeat("y", 300)}
	raw, err = a.fitMetadata(big)
	if err != nil || len(raw) <= 200 {
		t.Fatalf("expected the oversized metadata back unchanged: %d bytes (%v)", len(raw), err)
	}

	if _, err := a.fitMetadata(map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("expected an encoding error")
	}
}
