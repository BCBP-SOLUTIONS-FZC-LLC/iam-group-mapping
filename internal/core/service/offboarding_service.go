package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// OffboardingService implements port.TenantOffboardingService: cascading
// deletion of every mapping owned by an offboarded tenant. This is the
// service's only event-driven behavior — it consumes TenantMembershipsPurged
// and publishes nothing; its one side effect beyond the deletes is the
// config.group_mapping.purged audit entry, written in the same transaction.
type OffboardingService struct {
	purger  port.TenantMappingsPurger
	cache   port.Cache
	metrics *observability.Metrics
	logger  observability.SlogStyleLogger
	tracer  observability.Tracer
}

var _ port.TenantOffboardingService = (*OffboardingService)(nil)

// NewOffboardingService wires an OffboardingService from its ports. logger
// is the shared gincommon-backed Logger built once in main() — see
// NewGroupMappingService's doc comment.
func NewOffboardingService(
	purger port.TenantMappingsPurger,
	cache port.Cache,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer observability.Tracer,
) *OffboardingService {
	return &OffboardingService{
		purger:  purger,
		cache:   cache,
		metrics: metrics,
		logger:  observability.NewSlogStyleLogger(logger),
		tracer:  tracer,
	}
}

// HandleTenantOffboarded deletes every row scoped to tenantID from all
// three mapping tables — and records one config.group_mapping.purged audit
// entry for event — in one transaction, then invalidates the tenant's
// mappings cache entry. The cascade is idempotent, so it is safe to retry
// in full under at-least-once redelivery (the consumer adapter only marks
// the event processed after this method returns nil). A redelivery
// enqueues the same audit key with the same occurred_at: a no-op while the
// first entry is pending, an idempotent replay at Audit Log once it was
// delivered (platform-audit LLD §18.4).
func (s *OffboardingService) HandleTenantOffboarded(ctx context.Context, tenantID uuid.UUID, event port.PurgeEvent) error {
	ctx, span := s.tracer.Start(ctx, "OffboardingService.HandleTenantOffboarded")
	defer span.End()

	occurredAt := event.OccurredAt
	if occurredAt.IsZero() {
		// The envelope's time is the entry's stable business time. An event
		// without one (accepted by the consumer, as before) falls back to
		// now: a late redelivery could then record a second entry, which
		// beats recording none.
		occurredAt = time.Now().UTC()
		s.logger.WarnContext(ctx, "TenantMembershipsPurged has no event time; audit occurred_at is the processing time",
			observability.LogFieldTenantID, tenantID.String(), "event_id", event.ID.String())
	}
	ctx = port.WithAuditRecord(ctx, port.AuditRecord{
		EntryType:       port.AuditEntryPurged,
		Action:          "delete",
		SourceEventType: port.AuditSourceEventGroupMappingsPurged,
		SystemActor:     true,
		OccurredAt:      occurredAt,
		KeyParts:        []string{"purged", event.ID.String()},
		Metadata:        map[string]any{"event_id": event.ID.String()},
	})

	counts, err := s.purger.PurgeTenantMappings(ctx, tenantID)
	if err != nil {
		s.metrics.RecordOffboardingCascade(ctx, "error")
		return fmt.Errorf("purge tenant mappings: %w", err)
	}

	// Same fence as the write path: a Valkey blip must not leave the purged
	// tenant's snapshot servable by GM-1/3/6 for the 120s TTL unnoticed.
	invalidateMappings(ctx, s.cache, s.metrics, s.logger, tenantID)

	s.logger.InfoContext(ctx, "tenant offboarding cascade complete",
		observability.LogFieldTenantID, tenantID.String(),
		"event_id", event.ID.String(),
		"dept_role_deleted", counts.DeptRole,
		"tenant_role_deleted", counts.TenantRole,
		"dept_deleted", counts.Dept,
	)
	s.metrics.RecordOffboardingCascade(ctx, "success")
	return nil
}
