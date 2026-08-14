package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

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
	logger         *slog.Logger
	tracer         trace.Tracer
}

var _ port.TenantOffboardingService = (*OffboardingService)(nil)

// NewOffboardingService wires an OffboardingService from its ports.
func NewOffboardingService(
	deptRoleRepo port.GroupDeptRoleRepository,
	tenantRoleRepo port.GroupTenantRoleRepository,
	deptRepo port.GroupDeptRepository,
	cache port.Cache,
	metrics *observability.Metrics,
	logger *slog.Logger,
	tracer trace.Tracer,
) *OffboardingService {
	return &OffboardingService{
		deptRoleRepo:   deptRoleRepo,
		tenantRoleRepo: tenantRoleRepo,
		deptRepo:       deptRepo,
		cache:          cache,
		metrics:        metrics,
		logger:         logger,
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

	if err := s.cache.InvalidateMappings(ctx, tenantID); err != nil {
		s.logger.WarnContext(ctx, "mappings cache invalidation failed during offboarding", slog.String("error", err.Error()))
	}

	s.logger.InfoContext(ctx, "tenant offboarding cascade complete",
		slog.String(observability.LogFieldTenantID, tenantID.String()),
		slog.Int64("dept_role_deleted", deptRoleDeleted),
		slog.Int64("tenant_role_deleted", tenantRoleDeleted),
		slog.Int64("dept_deleted", deptDeleted),
	)
	s.metrics.RecordOffboardingCascade(ctx, "success")
	return nil
}
