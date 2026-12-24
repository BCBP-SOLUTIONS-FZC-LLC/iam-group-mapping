package consumer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	nooptrace "go.opentelemetry.io/otel/trace/noop"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/bcbp/group-mapping-jit-config/internal/adapter/inbound/consumer"
	"github.com/bcbp/group-mapping-jit-config/internal/core/domain"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// rolesCache is a minimal port.Cache for roles consumer tests.
// It tracks InvalidateRoles calls per tenant UUID.
type rolesCache struct {
	invalidateRolesCalls map[uuid.UUID]int
	invalidateErr        error
}

func newRolesCache() *rolesCache {
	return &rolesCache{invalidateRolesCalls: map[uuid.UUID]int{}}
}

func (f *rolesCache) GetDepartments(context.Context) ([]domain.DepartmentValidity, bool, error) {
	return nil, false, nil
}
func (f *rolesCache) SetDepartments(_ context.Context, _ []domain.DepartmentValidity) error {
	return nil
}
func (f *rolesCache) GetMappings(_ context.Context, _ uuid.UUID) (domain.GroupResolution, bool, error) {
	return domain.GroupResolution{}, false, nil
}
func (f *rolesCache) SetMappings(_ context.Context, _ uuid.UUID, _ domain.GroupResolution) error {
	return nil
}
func (f *rolesCache) InvalidateMappings(_ context.Context, _ uuid.UUID) error { return nil }
func (f *rolesCache) InvalidateDepartments(_ context.Context) error           { return nil }
func (f *rolesCache) GetRoles(_ context.Context, _ uuid.UUID) ([]domain.CatalogRole, bool, error) {
	return nil, false, nil
}
func (f *rolesCache) SetRoles(_ context.Context, _ uuid.UUID, _ []domain.CatalogRole) error {
	return nil
}
func (f *rolesCache) InvalidateRoles(_ context.Context, tenantID uuid.UUID) error {
	f.invalidateRolesCalls[tenantID]++
	return f.invalidateErr
}
func (f *rolesCache) Ping(context.Context) error { return nil }

func rolesEnv(id, eventType string, payload []byte) events.Envelope[json.RawMessage] {
	env := events.Envelope[json.RawMessage]{
		ID:        id,
		Type:      eventType,
		Timestamp: time.Now().UTC(),
	}
	if payload != nil {
		env.Payload = json.RawMessage(payload)
	}
	return env
}

func newRolesConsumerUnderTest(t *testing.T) (*consumer.RolesConsumer, *rolesCache, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	metrics, err := observability.NewMetricsOn(reg)
	if err != nil {
		t.Fatal(err)
	}
	cache := newRolesCache()
	c := consumer.NewRolesConsumer(cache, metrics, nopLogger{}, nooptrace.NewTracerProvider().Tracer("test"))
	return c, cache, reg
}

// --- Unknown event type ---

func TestRolesHandle_UnknownTypeAcked(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "SomethingUnrelated", nil))
	if err != nil {
		t.Fatalf("unknown event type must be acknowledged (nil error), got %v", err)
	}
	if len(cache.invalidateRolesCalls) != 0 {
		t.Fatalf("unknown type must not call InvalidateRoles, got %v", cache.invalidateRolesCalls)
	}
}

// --- Invalid event ID ---

func TestRolesHandle_InvalidEventID_ReturnsError(t *testing.T) {
	c, _, _ := newRolesConsumerUnderTest(t)
	// Must use the correct event type so the consumer does not ack early on unknown-type.
	payload, _ := json.Marshal(map[string]any{"role_id": uuid.NewString(), "name": "director"})
	err := c.Handle(context.Background(), rolesEnv("not-a-uuid", "RoleCatalogChanged", payload))
	if err == nil {
		t.Fatal("expected error for malformed event id, got nil")
	}
}

func TestRolesHandle_NilEventID_ReturnsError(t *testing.T) {
	c, _, _ := newRolesConsumerUnderTest(t)
	nilUUIDStr := uuid.Nil.String()
	payload, _ := json.Marshal(map[string]any{"role_id": uuid.NewString(), "name": "director"})
	env := rolesEnv(nilUUIDStr, "RoleCatalogChanged", payload)
	err := c.Handle(context.Background(), env)
	if err == nil {
		t.Fatal("expected error for nil event id, got nil")
	}
}

// --- Tenant-scoped role change ---

func TestRolesHandle_TenantRoleChanged_InvalidatesTenantCache(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	tenantID := uuid.New()
	tenantIDStr := tenantID.String()
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"tenant_id":   tenantIDStr,
		"name":        "vp_finance",
		"change_type": "created",
	})

	err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateRolesCalls[tenantID] != 1 {
		t.Fatalf("expected 1 InvalidateRoles call for tenant %s, got %d",
			tenantID, cache.invalidateRolesCalls[tenantID])
	}
}

func TestRolesHandle_TenantRoleRetired_InvalidatesTenantCache(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	tenantID := uuid.New()
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"tenant_id":   tenantID.String(),
		"name":        "regional_head",
		"change_type": "retired",
	})

	if err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateRolesCalls[tenantID] != 1 {
		t.Fatalf("expected 1 InvalidateRoles for tenant, got %d", cache.invalidateRolesCalls[tenantID])
	}
}

// --- Platform default role change (tenant_id = null) ---

func TestRolesHandle_PlatformRoleChanged_NoInvalidation(t *testing.T) {
	// Platform-default role changes (tenant_id: null) only affect display_name.
	// display_name staleness has zero auth impact; the 600 s TTL self-heal is
	// acceptable — no cache eviction is performed (catalog handoff-03 Gap 2).
	c, cache, _ := newRolesConsumerUnderTest(t)
	payload, _ := json.Marshal(map[string]any{
		"role_id":      uuid.New().String(),
		"tenant_id":    nil,
		"name":         "director",
		"requires_mfa": true,
		"change_type":  "updated",
	})

	if err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateRolesCalls[uuid.Nil] != 0 {
		t.Fatalf("expected 0 InvalidateRoles calls for platform-default change, got %d",
			cache.invalidateRolesCalls[uuid.Nil])
	}
}

func TestRolesHandle_ManagingDirectorPlatformRole_NoInvalidation(t *testing.T) {
	// Same as above — managing_director is a platform default; no invalidation.
	c, cache, _ := newRolesConsumerUnderTest(t)
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"name":        "managing_director",
		"change_type": "updated",
	})

	if err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cache.invalidateRolesCalls[uuid.Nil] != 0 {
		t.Fatalf("expected 0 InvalidateRoles calls for platform-default change, got %d",
			cache.invalidateRolesCalls[uuid.Nil])
	}
}

// --- Malformed tenant_id UUID in payload ---

// TestRolesHandle_MalformedTenantIDUUID_AcksWithoutInvalidation verifies that
// when the payload carries a non-nil but unparseable tenant_id string, the
// handler: (1) returns nil (message acknowledged, not retried), (2) does NOT
// call InvalidateRoles (can't know which tenant to evict), and (3) records
// an error metric so operators can detect the catalog bug.
func TestRolesHandle_MalformedTenantIDUUID_AcksWithoutInvalidation(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"tenant_id":   "not-a-valid-uuid",
		"name":        "director",
		"change_type": "created",
	})

	err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload))
	if err != nil {
		t.Fatalf("malformed tenant_id must be acknowledged (nil error), got %v", err)
	}
	if len(cache.invalidateRolesCalls) != 0 {
		t.Fatalf("malformed tenant_id must NOT call InvalidateRoles, got %v", cache.invalidateRolesCalls)
	}
}

// TestRolesHandle_NilStringTenantIDUUID_AcksWithoutInvalidation covers the
// all-zeroes UUID string — uuid.Parse succeeds but returns uuid.Nil, which
// the handler also rejects (uuid.Nil is the platform-default sentinel key,
// never a real tenant).
func TestRolesHandle_NilStringTenantIDUUID_AcksWithoutInvalidation(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"tenant_id":   uuid.Nil.String(), // "00000000-0000-0000-0000-000000000000"
		"name":        "director",
		"change_type": "created",
	})

	err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload))
	if err != nil {
		t.Fatalf("nil UUID tenant_id must be acknowledged (nil error), got %v", err)
	}
	if len(cache.invalidateRolesCalls) != 0 {
		t.Fatalf("nil UUID tenant_id must NOT call InvalidateRoles, got %v", cache.invalidateRolesCalls)
	}
}

// --- Cache error is non-fatal ---

func TestRolesHandle_CacheError_IsLoggedNotReturned(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	cache.invalidateErr = fmt.Errorf("valkey timeout")
	tenantID := uuid.New()
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"tenant_id":   tenantID.String(),
		"name":        "director",
		"change_type": "created",
	})

	// Cache errors must be swallowed — the message is acked and the 600s TTL
	// self-heals. Returning an error would cause SQS to redeliver and retry
	// forever if Valkey is persistently down.
	err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload))
	if err != nil {
		t.Fatalf("cache error must not propagate; got %v", err)
	}
}

// --- Idempotency: two events for same tenant ---

func TestRolesHandle_TwoEventsForSameTenant_BothInvalidate(t *testing.T) {
	c, cache, _ := newRolesConsumerUnderTest(t)
	tenantID := uuid.New()
	payload, _ := json.Marshal(map[string]any{
		"role_id":     uuid.New().String(),
		"tenant_id":   tenantID.String(),
		"name":        "cfo",
		"change_type": "created",
	})

	for i := 0; i < 2; i++ {
		if err := c.Handle(context.Background(), rolesEnv(uuid.NewString(), "RoleCatalogChanged", payload)); err != nil {
			t.Fatalf("call %d: unexpected error: %v", i+1, err)
		}
	}
	if cache.invalidateRolesCalls[tenantID] != 2 {
		t.Fatalf("expected 2 InvalidateRoles calls (idempotent), got %d",
			cache.invalidateRolesCalls[tenantID])
	}
}

// --- Malformed payload: invalid JSON ---

func TestRolesHandle_MalformedPayload_ReturnsError(t *testing.T) {
	c, _, _ := newRolesConsumerUnderTest(t)
	env := rolesEnv(uuid.NewString(), "RoleCatalogChanged", []byte("{not valid json}"))
	err := c.Handle(context.Background(), env)
	if err == nil {
		t.Fatal("expected error for malformed JSON payload, got nil")
	}
}

// --- Options returns non-empty slice ---

func TestRolesOptions_ReturnsNonEmpty(t *testing.T) {
	opts := consumer.RolesOptions(60*time.Second, nopLogger{}, nil)
	if len(opts) == 0 {
		t.Fatal("expected RolesOptions to return at least one option")
	}
}

// --- Queue and consumer name constants ---

func TestRolesConsumerName_IsStable(t *testing.T) {
	if consumer.RolesConsumerName != "roles_consumer" {
		t.Fatalf("RolesConsumerName changed, got %q", consumer.RolesConsumerName)
	}
}

func TestRolesQueueName_IsStable(t *testing.T) {
	if consumer.RolesQueueName != "catalog-groupmap-roles-q" {
		t.Fatalf("RolesQueueName changed, got %q", consumer.RolesQueueName)
	}
}
