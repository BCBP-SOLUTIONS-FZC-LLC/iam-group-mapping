package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/core/service"
)

// fakePurger is an in-memory port.TenantMappingsPurger over the three fake
// repositories; it records the AuditRecord each purge carried.
type fakePurger struct {
	deptRole   *fakeDeptRoleRepo
	tenantRole *fakeTenantRoleRepo
	dept       *fakeDeptRepo
	err        error
	records    []port.AuditRecord
}

func (f *fakePurger) PurgeTenantMappings(ctx context.Context, tenantID uuid.UUID) (port.PurgeCounts, error) {
	if f.err != nil {
		return port.PurgeCounts{}, f.err
	}
	if rec, ok := port.AuditRecordFromContext(ctx); ok {
		f.records = append(f.records, rec)
	}
	c := port.PurgeCounts{
		DeptRole:   int64(len(f.deptRole.byTenant[tenantID])),
		TenantRole: int64(len(f.tenantRole.byTenant[tenantID])),
		Dept:       int64(len(f.dept.byTenant[tenantID])),
	}
	delete(f.deptRole.byTenant, tenantID)
	delete(f.tenantRole.byTenant, tenantID)
	delete(f.dept.byTenant, tenantID)
	return c, nil
}

func newTestOffboardingService(t *testing.T) (*service.OffboardingService, *fakePurger, *fakeCache) {
	purger := &fakePurger{deptRole: newFakeDeptRoleRepo(), tenantRole: newFakeTenantRoleRepo(), dept: newFakeDeptRepo()}
	cache := newFakeCache()
	tracer := nooptrace.NewTracerProvider().Tracer("test")
	svc := service.NewOffboardingService(purger, cache, testMetrics(t), testLogger(), tracer)
	return svc, purger, cache
}

func TestHandleTenantOffboarded_DeletesAllThreeTablesAndInvalidatesCache(t *testing.T) {
	svc, purger, cache := newTestOffboardingService(t)
	tenantID := uuid.New()

	purger.deptRole.byTenant[tenantID] = []domain.GroupDeptRoleMapping{{KeycloakGroupName: "a"}}
	purger.tenantRole.byTenant[tenantID] = []domain.GroupTenantRoleMapping{{KeycloakGroupName: "b"}}
	purger.dept.byTenant[tenantID] = []domain.GroupDeptMapping{{KeycloakGroupName: "c"}}
	cache.mappings[tenantID] = domain.NewGroupResolution()

	if err := svc.HandleTenantOffboarded(context.Background(), tenantID, port.PurgeEvent{ID: uuid.New(), OccurredAt: time.Now()}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if _, ok := purger.deptRole.byTenant[tenantID]; ok {
		t.Fatal("expected dept role mappings to be deleted")
	}
	if _, ok := purger.tenantRole.byTenant[tenantID]; ok {
		t.Fatal("expected tenant role mappings to be deleted")
	}
	if _, ok := purger.dept.byTenant[tenantID]; ok {
		t.Fatal("expected dept mappings to be deleted")
	}
	if _, ok := cache.mappings[tenantID]; ok {
		t.Fatal("expected mappings cache to be invalidated")
	}
}

// The purge's audit record is keyed by the event and dated by it, so a
// redelivery produces the same key and occurred_at (platform-audit §18.4).
func TestHandleTenantOffboarded_RecordsPurgeAuditEntryFromEvent(t *testing.T) {
	svc, purger, _ := newTestOffboardingService(t)
	event := port.PurgeEvent{ID: uuid.New(), OccurredAt: time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)}

	for range 2 { // a redelivery
		if err := svc.HandleTenantOffboarded(context.Background(), uuid.New(), event); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	if len(purger.records) != 2 {
		t.Fatalf("expected one audit record per purge, got %d", len(purger.records))
	}
	rec := purger.records[0]
	if rec.EntryType != port.AuditEntryPurged || rec.Action != "delete" || rec.SourceEventType != port.AuditSourceEventGroupMappingsPurged {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if !rec.SystemActor {
		t.Fatal("a purge is a system action")
	}
	if !rec.OccurredAt.Equal(event.OccurredAt) {
		t.Fatalf("occurred_at must be the event's time, got %s", rec.OccurredAt)
	}
	if len(rec.KeyParts) != 2 || rec.KeyParts[0] != "purged" || rec.KeyParts[1] != event.ID.String() {
		t.Fatalf("key must be (purged, event id), got %v", rec.KeyParts)
	}
	if rec.Metadata["event_id"] != event.ID.String() {
		t.Fatalf("metadata must carry the event id, got %v", rec.Metadata)
	}
	again := purger.records[1]
	if !again.OccurredAt.Equal(rec.OccurredAt) || again.KeyParts[1] != rec.KeyParts[1] {
		t.Fatal("a redelivery must carry the same key and occurred_at")
	}
}

func TestHandleTenantOffboarded_EventWithoutTimeFallsBackToNow(t *testing.T) {
	svc, purger, _ := newTestOffboardingService(t)
	before := time.Now()
	if err := svc.HandleTenantOffboarded(context.Background(), uuid.New(), port.PurgeEvent{ID: uuid.New()}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := purger.records[0].OccurredAt; got.Before(before) || got.After(time.Now()) {
		t.Fatalf("expected occurred_at to fall back to the processing time, got %s", got)
	}
}

func TestHandleTenantOffboarded_IsIdempotent(t *testing.T) {
	svc, purger, _ := newTestOffboardingService(t)
	tenantID := uuid.New()
	purger.deptRole.byTenant[tenantID] = []domain.GroupDeptRoleMapping{{KeycloakGroupName: "a"}}
	event := port.PurgeEvent{ID: uuid.New(), OccurredAt: time.Now()}

	if err := svc.HandleTenantOffboarded(context.Background(), tenantID, event); err != nil {
		t.Fatalf("unexpected error on first call: %v", err)
	}
	// Second call for the same tenant, e.g. a duplicate/redelivered event
	// that reached the service layer: nothing is left to delete, and that
	// must not be an error.
	if err := svc.HandleTenantOffboarded(context.Background(), tenantID, event); err != nil {
		t.Fatalf("unexpected error on second (idempotent) call: %v", err)
	}
}

func TestHandleTenantOffboarded_PropagatesPurgeError(t *testing.T) {
	svc, purger, _ := newTestOffboardingService(t)
	wantErr := errors.New("db unavailable")
	purger.err = wantErr

	err := svc.HandleTenantOffboarded(context.Background(), uuid.New(), port.PurgeEvent{ID: uuid.New(), OccurredAt: time.Now()})
	if err == nil || !errors.Is(err, wantErr) {
		t.Fatalf("expected wrapped purge error, got %v", err)
	}
}

func TestHandleTenantOffboarded_CacheInvalidationFailureIsNonFatal(t *testing.T) {
	svc, _, cache := newTestOffboardingService(t)
	cache.invalidateErr = errors.New("valkey unreachable")

	if err := svc.HandleTenantOffboarded(context.Background(), uuid.New(), port.PurgeEvent{ID: uuid.New(), OccurredAt: time.Now()}); err != nil {
		t.Fatalf("expected a cache invalidation failure to be logged, not returned: %v", err)
	}
}
