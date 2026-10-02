package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// OffboardingService implements port.TenantOffboardingService: cascading
// deletion of every mapping owned by an offboarded tenant. This is the
// service's only event-driven behavior — it consumes TenantOffboarded and
// emits nothing.
type OffboardingService struct {
	deptRoleRepo   port.GroupDeptRoleRepository
	tenantRoleRepo port.GroupTenantRoleRepository
	deptRepo       port.GroupDeptRepository
	cache          port.Cache
	metrics        *observability.Metrics
	logger         observability.SlogStyleLogger
	tracer         observability.Tracer
}

var _ port.TenantOffboardingService = (*OffboardingService)(nil)

// NewOffboardingService wires an OffboardingService from its ports. logger
// is the shared gincommon-backed Logger built once in main() — see
// NewGroupMappingService's doc comment.
func NewOffboardingService(
	deptRoleRepo port.GroupDeptRoleRepository,
	tenantRoleRepo port.GroupTenantRoleRepository,
	deptRepo port.GroupDeptRepository,
	cache port.Cache,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer observability.Tracer,
) *OffboardingService {
	return &OffboardingService{
		deptRoleRepo:   deptRoleRepo,
		tenantRoleRepo: tenantRoleRepo,
		deptRepo:       deptRepo,
		cache:          cache,
		metrics:        metrics,
		logger:         observability.NewSlogStyleLogger(logger),
		tracer:         tracer,
	}
}

// HandleTenantOffboarded deletes every row scoped to tenantID from all
// three mapping tables and invalidates the tenant's mappings cache entry.
// Each delete is independently idempotent (deleting rows that no longer
// exist is a no-op), so the whole cascade is safe to retry in full if any
// step fails partway through — which is exactly what happens under
// at-least-once event redelivery, since the consumer adapter only marks
// the triggering event as processed after this method returns nil.
func (s *OffboardingService) HandleTenantOffboarded(ctx context.Context, tenantID uuid.UUID) error {
	ctx, span := s.tracer.Start(ctx, "OffboardingService.HandleTenantOffboarded")
	defer span.End()

	deptRoleDeleted, err := s.deptRoleRepo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		s.metrics.RecordOffboardingCascade(ctx, "error")
		return fmt.Errorf("delete dept role mappings: %w", err)
	}

	tenantRoleDeleted, err := s.tenantRoleRepo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		s.metrics.RecordOffboardingCascade(ctx, "error")
		return fmt.Errorf("delete tenant role mappings: %w", err)
	}

	deptDeleted, err := s.deptRepo.DeleteTenantMappings(ctx, tenantID)
	if err != nil {
		s.metrics.RecordOffboardingCascade(ctx, "error")
		return fmt.Errorf("delete dept mappings: %w", err)
	}

	// Same fence as the write path: a Valkey blip must not leave the purged
	// tenant's snapshot servable by GM-1/3/6 for the 120s TTL unnoticed.
	invalidateMappings(ctx, s.cache, s.metrics, s.logger, tenantID)

	s.logger.InfoContext(ctx, "tenant offboarding cascade complete",
		observability.LogFieldTenantID, tenantID.String(),
		"dept_role_deleted", deptRoleDeleted,
		"tenant_role_deleted", tenantRoleDeleted,
		"dept_deleted", deptDeleted,
	)
	s.metrics.RecordOffboardingCascade(ctx, "success")
	return nil
}
