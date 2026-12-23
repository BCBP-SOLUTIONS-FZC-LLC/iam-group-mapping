package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// RolesConsumerName is this consumer's label in metrics and log fields.
const RolesConsumerName = "roles_consumer"

// RolesQueueName is the logical name of the SQS queue this consumer reads.
// The SQS URL itself comes from CATALOG_ROLES_SQS_QUEUE_URL.
const RolesQueueName = "catalog-groupmap-roles-q"

// eventRoleCatalogChanged is the event type emitted by iam-catalog-admin
// whenever a role is created, updated or retired (ADR-0009).
const eventRoleCatalogChanged = "RoleCatalogChanged"

// rolesInvalidationTimeout bounds each gm:roles cache deletion attempt.
const rolesInvalidationTimeout = 2 * time.Second

// roleCatalogChangedData is the payload of the RoleCatalogChanged event.
type roleCatalogChangedData struct {
	RoleID     string  `json:"role_id"`
	TenantID   *string `json:"tenant_id"` // null for platform defaults
	Name       string  `json:"name"`
	ChangeType string  `json:"change_type"` // created | updated | retired
}

// RolesConsumer handles catalog-groupmap-roles-q messages from iam-catalog-admin.
// Its job is to evict the gm:roles:{tenant} cache entry so the next GM-5 write
// fetches fresh role data from the Catalog Service.
//
// For platform default role changes (tenant_id IS NULL), all cached tenant
// role lists are potentially stale — but we have no efficient cross-tenant
// invalidation. We use a nil UUID as the cache key sentinel for platform
// defaults and also attempt a targeted eviction when the event carries a
// tenant_id. A self-heal on TTL (600s) is the safety net.
//
// No processed_events dedup: evicting gm:roles twice is idempotent.
type RolesConsumer struct {
	cache   port.Cache
	metrics *observability.Metrics
	logger  observability.SlogStyleLogger
	tracer  observability.Tracer
}

// NewRolesConsumer builds a RolesConsumer and pre-initializes the
// iam_group_mapping_dead_lettered_messages_total series for this queue and
// event type at 0, so an alert on a first dead letter fires immediately
// rather than requiring a prior success sample (same pattern as
// NewOffboardingConsumer and metrics.InitDeadLetterSeries).
func NewRolesConsumer(cache port.Cache, metrics *observability.Metrics, logger port.Logger, tracer observability.Tracer) *RolesConsumer {
	metrics.InitDeadLetterSeries(RolesQueueName, eventRoleCatalogChanged)
	return &RolesConsumer{
		cache:   cache,
		metrics: metrics,
		logger:  observability.NewSlogStyleLogger(logger),
		tracer:  tracer,
	}
}

// Handle implements events.Handler for catalog-groupmap-roles-q.
func (c *RolesConsumer) Handle(ctx context.Context, env events.Envelope[json.RawMessage]) error {
	ctx, span := c.tracer.Start(ctx, "RolesConsumer.Handle")
	defer span.End()

	if env.Type != eventRoleCatalogChanged {
		if c.metrics != nil {
			c.metrics.RecordUnknownEventAcknowledged(RolesConsumerName, env.Type)
		}
		c.logger.InfoContext(ctx, "roles consumer: unknown event type — acknowledging",
			"event_type", env.Type, "event_id", env.ID, "consumer", RolesConsumerName)
		return nil
	}

	eventID, err := uuid.Parse(env.ID)
	if err != nil {
		return fmt.Errorf("roles consumer: invalid event id %q: %w", env.ID, err)
	}
	if eventID == uuid.Nil {
		return fmt.Errorf("roles consumer: event id must not be the nil UUID %s: %w", env.ID, ErrMalformedEnvelope)
	}

	var data roleCatalogChangedData
	if err := json.Unmarshal(env.Payload, &data); err != nil {
		return fmt.Errorf("roles consumer: unmarshal payload: %w", err)
	}

	invalidCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rolesInvalidationTimeout)
	defer cancel()

	if data.TenantID != nil {
		tenantID, parseErr := uuid.Parse(*data.TenantID)
		if parseErr != nil || tenantID == uuid.Nil {
			// Malformed tenant_id in a RoleCatalogChanged event from iam-catalog-admin.
			// Acknowledge the message (do not retry — the same bytes will fail again)
			// but log a warning and record an error metric so operators can detect the
			// catalog bug. The gm:roles cache for this tenant will self-heal on TTL.
			c.logger.WarnContext(ctx, "roles consumer: RoleCatalogChanged payload has malformed or nil tenant_id — acknowledging without cache invalidation; gm:roles will self-heal on TTL",
				"event_id", env.ID, "raw_tenant_id", *data.TenantID, "role_name", data.Name)
			if c.metrics != nil {
				c.metrics.RecordRolesInvalidation("error")
			}
			return nil
		}
		// tenantID is a valid non-nil UUID at this point.
		if err := c.cache.InvalidateRoles(invalidCtx, tenantID); err != nil {
			c.logger.WarnContext(ctx, "roles consumer: failed to invalidate gm:roles — will self-heal on TTL",
				"event_id", env.ID, observability.LogFieldTenantID, tenantID.String(), "error", err.Error())
			if c.metrics != nil {
				c.metrics.RecordRolesInvalidation("error")
			}
		} else {
			c.logger.InfoContext(ctx, "roles consumer: invalidated gm:roles on RoleCatalogChanged",
				"event_id", env.ID, observability.LogFieldTenantID, tenantID.String(),
				"role_name", data.Name, "change_type", data.ChangeType)
			if c.metrics != nil {
				c.metrics.RecordRolesInvalidation("success")
			}
		}
	} else {
		// Platform default role changed — invalidate the nil-UUID sentinel key.
		if err := c.cache.InvalidateRoles(invalidCtx, uuid.Nil); err != nil {
			c.logger.WarnContext(ctx, "roles consumer: failed to invalidate platform gm:roles — will self-heal on TTL",
				"event_id", env.ID, "role_name", data.Name, "error", err.Error())
			if c.metrics != nil {
				c.metrics.RecordRolesInvalidation("error")
			}
		} else {
			c.logger.InfoContext(ctx, "roles consumer: invalidated platform gm:roles on RoleCatalogChanged",
				"event_id", env.ID, "role_name", data.Name, "change_type", data.ChangeType)
			if c.metrics != nil {
				c.metrics.RecordRolesInvalidation("success")
			}
		}
	}

	return nil
}

// rolesHandlerTimeout bounds one RoleCatalogChanged handler call.
const rolesHandlerTimeout = 10 * time.Second

// rolesDrainTimeout bounds Stop()'s wait for in-flight handler calls.
const rolesDrainTimeout = 12 * time.Second

// rolesDLQObserveReceiveCount is the ApproximateReceiveCount above which
// platform-events hands a delivery to the dead-letter handler.
const rolesDLQObserveReceiveCount = 4

// RolesOptions returns the consumer option set for catalog-groupmap-roles-q.
func RolesOptions(visibilityTimeout time.Duration, logger port.Logger, metrics *observability.Metrics) []events.ConsumerOption {
	return []events.ConsumerOption{
		events.WithConcurrency(1),
		events.WithMaxReceiveCount(rolesDLQObserveReceiveCount),
		events.WithDeadLetterHandler(rolesDeadLetterHandler(logger, metrics)),
		events.WithConsumerCodec(events.GlueDecodeCodec{}),
		events.WithVisibilityTimeout(visibilityTimeout),
		events.WithHandlerTimeout(rolesHandlerTimeout),
		events.WithDrainTimeout(rolesDrainTimeout),
	}
}

func rolesDeadLetterHandler(logger port.Logger, metrics *observability.Metrics) events.Handler {
	log := observability.NewSlogStyleLogger(logger)
	return func(ctx context.Context, env events.Envelope[json.RawMessage]) error {
		if metrics != nil {
			metrics.RecordMessageDeadLettered(RolesQueueName, env.Type, observability.DLQReasonRetriesExhausted)
		}
		log.ErrorContext(ctx, "catalog-groupmap-roles-q: message exhausted retries, leaving for SQS redrive",
			"event_id", env.ID, "event_type", env.Type)
		return errors.New("rolesDeadLetterHandler: no DLQ forwarding, leaving for SQS redrive")
	}
}
