// Package consumer implements the inbound adapter for this service's ONLY
// event-driven behavior: consuming TenantMembershipsPurged from
// tenant-lifecycle-groupmap-q and cascading the deletion of every mapping
// owned by that tenant. This service publishes zero events — there is no
// event outbox (platform-audit's pending_audit_entries is an audit outbox,
// delivered over HTTP), no SNS producer, and no glue registration anywhere
// in this codebase.
//
// TenantMembershipsPurged is iam-org-membership's tenant-scoped cascade
// signal on iam.membership.events (renamed from TenantOffboarded so it no
// longer collides with Realm Provisioner's own, differently-scoped
// TenantOffboarded event, which Core only consumes, never re-emits). This
// consumer was originally built against the pre-rename name — updated here
// to match Core's current contract.
package consumer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	events "github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/events"
	"github.com/BCBP-SOLUTIONS-FZC-LLC/platform-events/v2/pkg/inbox"
	"github.com/bcbp/group-mapping-jit-config/internal/core/port"
	"github.com/bcbp/group-mapping-jit-config/internal/observability"
)

// Metrics for the offboarding cascade itself
// (iam_group_mapping_tenant_offboarding_cascade_total) are recorded by
// internal/core/service.OffboardingService, not here — this adapter only
// dedups and delegates.
//
// processed_events' 8-day retention (LLD EVENTS section, matching the
// source queue's 8-day message retention so a dedup record never expires
// while a redelivery could still plausibly arrive; maxEventAge refuses
// anything older) is enforced by a periodic batched sweep against
// processed_at, not a per-row expiry — see the processedEventRetention
// constant and the inbox.Store.Prune call in cmd/group-mapping/main.go, not
// here at MarkProcessed time.

const tenantMembershipsPurgedEventType = "TenantMembershipsPurged"

// ConsumedEventTypes lists every event type any consumer in this package
// handles, for platform-events' events.WithEventTypes metric label set.
// ADR-0009: RoleCatalogChanged added for the roles consumer.
var ConsumedEventTypes = []string{tenantMembershipsPurgedEventType, eventDepartmentCatalogChanged, eventRoleCatalogChanged}

// Permanent rejects: the same bytes fail on every redelivery, so the
// pipeline's DLQ router (dlq.go) forwards them to the DLQ at once instead of
// burning the queue's retry budget. Handle wraps each with %w; dlqReason
// maps them to their DLQReason.
var (
	// ErrMalformedEnvelope: an empty type, or an id or tenant_id that is not
	// a UUID.
	ErrMalformedEnvelope = errors.New("malformed envelope")
	// ErrPayloadMismatch: data is not a JSON object, or its tenant_id
	// differs from the envelope's.
	ErrPayloadMismatch = errors.New("payload does not match its envelope")
	// ErrStalePurge: a purge older than maxEventAge with no operator
	// override (STALE_PURGE_OVERRIDE_EVENT_IDS).
	ErrStalePurge = errors.New("stale purge refused")
)

// OffboardingConsumer implements a platform-events Handler for
// tenant-lifecycle-groupmap-q. The envelope's own ID/Type/TenantID fields
// (the canonical platform-events wire format — see api/asyncapi.yaml) carry
// everything this cascade needs; TenantMembershipsPurged's payload
// (tenant_id, actor_id) has no additional fields this cascade needs beyond
// the envelope's own TenantID (mirrors iam-org-membership's
// MembershipEventConsumer handling of the same event type).
type OffboardingConsumer struct {
	service port.TenantOffboardingService
	metrics *observability.Metrics
	logger  observability.SlogStyleLogger
	tracer  observability.Tracer

	// staleOverrides are event ids an operator has confirmed may be applied
	// despite being older than maxEventAge (see AllowStaleEvents).
	staleOverrides map[uuid.UUID]struct{}
}

// AllowStaleEvents lets the given event ids through the stale-purge guard
// (STALE_PURGE_OVERRIDE_EVENT_IDS). Call before the consumer starts.
func (c *OffboardingConsumer) AllowStaleEvents(ids []uuid.UUID) {
	c.staleOverrides = make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		c.staleOverrides[id] = struct{}{}
	}
}

// NewOffboardingConsumer builds an OffboardingConsumer. logger is the
// shared gincommon-backed Logger built once in main() — see
// service.NewGroupMappingService's doc comment. metrics may be nil in
// tests; production always passes the process-wide collectors.
func NewOffboardingConsumer(
	service port.TenantOffboardingService,
	metrics *observability.Metrics,
	logger port.Logger,
	tracer observability.Tracer,
) *OffboardingConsumer {
	metrics.InitDeadLetterSeries(QueueName, tenantMembershipsPurgedEventType)
	return &OffboardingConsumer{
		service: service,
		metrics: metrics,
		logger:  observability.NewSlogStyleLogger(logger),
		tracer:  tracer,
	}
}

// QueueName is the logical name of the queue this consumer reads: the
// queue label of iam_group_mapping_dead_lettered_messages_total. It is the
// name, not SQS_QUEUE_URL, so the label stays one bounded value in every
// account and region. (platform-events labels its platform_messages_* and
// platform_duplicate_messages_total series queue= with the last segment of
// SQS_QUEUE_URL, which is this name.)
const QueueName = "tenant-lifecycle-groupmap-q"

// maxEventAge is the oldest TenantMembershipsPurged this consumer applies
// automatically. It equals the processed_events retention
// (cmd/group-mapping's processedEventRetention, 8 days — the source queue's
// message retention; the DLQ keeps 14): past it the dedup record may be
// gone.
const maxEventAge = 8 * 24 * time.Hour

// ConsumerName is this consumer's name in platform-events' inbox ledger
// (processed_events.consumer) and its metrics.
const ConsumerName = "offboarding_consumer"

// WithDedup returns Handle wrapped by platform-events' inbox: a redelivered
// envelope ID already recorded in processed_events is acknowledged without
// running Handle (platform-events' platform_duplicate_messages_total), and an ID is recorded only
// after Handle returns nil — so a crash mid-cascade reprocesses on
// redelivery, which is safe because the cascade is idempotent. This is how
// cmd/group-mapping wires the SQS consumer; Handle itself does no dedup.
func (c *OffboardingConsumer) WithDedup(ledger inbox.Ledger) events.Handler {
	return inbox.Handler(ledger, c.Handle)
}

// Handle implements events.Handler (wrapped by WithDedup in production).
//
// Returning a non-nil error leaves the message on the queue for redelivery
// by platform-events' Consumer (and is not recorded by the inbox); since
// the cascade is itself idempotent, redelivery after a partial failure is
// always safe. Returning nil — including for an unknown event type —
// lets the inbox record the ID, so a redelivery is acknowledged cheaply.
func (c *OffboardingConsumer) Handle(ctx context.Context, env events.Envelope[json.RawMessage]) error {
	ctx, span := c.tracer.Start(ctx, "OffboardingConsumer.Handle")
	defer span.End()

	// An empty type is malformed, not a TenantMembershipsPurged: this
	// handler deletes a tenant's entire configuration, so it runs only on
	// an exact type match. Returning an error (rather than acking) lets the
	// message reach the DLQ where it is visible, instead of either purging
	// on a guess or vanishing.
	if env.Type == "" {
		return fmt.Errorf("offboardingconsumer: envelope %q has no type: %w", env.ID, ErrMalformedEnvelope)
	}
	if env.Type != tenantMembershipsPurgedEventType {
		// Forward-compat (org-membership / realm-provisioner pattern): an
		// event type with no wired handler is logged, counted and acked; the
		// inbox records its ID so a redelivery cannot storm the consumer.
		if c.metrics != nil {
			c.metrics.RecordUnknownEventAcknowledged(ConsumerName, env.Type)
		}
		c.logger.InfoContext(ctx, "unknown event type — silently acknowledging",
			"event_type", env.Type, "event_id", env.ID, observability.LogFieldTenantID, env.TenantID, "consumer", ConsumerName)
		return nil
	}

	eventID, err := uuid.Parse(env.ID)
	if err != nil || eventID == uuid.Nil {
		return fmt.Errorf("offboardingconsumer: envelope has invalid or missing id %q: %w", env.ID, ErrMalformedEnvelope)
	}
	tenantID, err := uuid.Parse(env.TenantID)
	if err != nil || tenantID == uuid.Nil {
		return fmt.Errorf("offboardingconsumer: envelope %s has invalid or missing tenant_id %q: %w", env.ID, env.TenantID, ErrMalformedEnvelope)
	}
	if payloadErr := checkPayloadTenant(env.Payload, tenantID); payloadErr != nil {
		return fmt.Errorf("offboardingconsumer: envelope %s: %w: %w", env.ID, ErrPayloadMismatch, payloadErr)
	}
	// A purge older than the processed_events retention can no longer be
	// reliably deduplicated, so a DLQ redrive or very late redelivery would
	// re-run the cascade — possibly against a tenant re-onboarded under the
	// same id since, wiping its live configuration. Refuse it (the inbox
	// wrapper checks dedup first, so a late duplicate of an already-applied
	// purge is still acked quietly): the error sends it to the DLQ, paging
	// GroupMappingPurgeMessageDeadLettered. A redrive keeps the original
	// timestamp, so an operator who has confirmed the purge still applies
	// lets that exact event through with STALE_PURGE_OVERRIDE_EVENT_IDS
	// (docs/runbooks.md). A missing timestamp is accepted, as before.
	if !env.Timestamp.IsZero() && time.Since(env.Timestamp) > maxEventAge {
		if _, allowed := c.staleOverrides[eventID]; !allowed {
			return fmt.Errorf("offboardingconsumer: envelope %s for tenant %s is from %s, older than the %s dedup window — refusing to replay a stale purge; confirm it still applies, then allow it via STALE_PURGE_OVERRIDE_EVENT_IDS and redrive: %w",
				env.ID, tenantID, env.Timestamp.UTC().Format(time.RFC3339), maxEventAge, ErrStalePurge)
		}
		c.logger.WarnContext(ctx, "applying stale TenantMembershipsPurged allowed by operator override",
			observability.LogFieldTenantID, tenantID.String(), "event_id", eventID.String())
	}

	// The purge's audit entry is keyed by the event id and dated by the
	// envelope's time, so a redelivery replays it instead of adding one.
	if err := c.service.HandleTenantOffboarded(ctx, tenantID, port.PurgeEvent{ID: eventID, OccurredAt: env.Timestamp}); err != nil {
		return fmt.Errorf("offboardingconsumer: handle tenant offboarded for tenant %s: %w", tenantID, err)
	}

	c.logger.InfoContext(ctx, "TenantMembershipsPurged cascade complete",
		observability.LogFieldTenantID, tenantID.String(), "event_id", eventID.String())
	return nil
}

// purgedPayload is the one TenantMembershipsPurged payload field this
// consumer cross-checks (api/asyncapi.yaml: data.tenant_id).
type purgedPayload struct {
	TenantID string `json:"tenant_id"`
}

// checkPayloadTenant rejects an event whose payload names a different
// tenant than its envelope — a producer bug that would otherwise purge the
// wrong tenant's mappings. An absent or null payload, or one without
// tenant_id, is accepted: the envelope's tenant_id is authoritative, as it
// has always been. A payload that is not a JSON object is malformed.
func checkPayloadTenant(raw json.RawMessage, envelopeTenant uuid.UUID) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var p purgedPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("decode payload: %w", err)
	}
	if p.TenantID == "" {
		return nil
	}
	payloadTenant, err := uuid.Parse(p.TenantID)
	if err != nil || payloadTenant != envelopeTenant {
		return fmt.Errorf("payload tenant_id %q does not match envelope tenant_id %s", p.TenantID, envelopeTenant)
	}
	return nil
}
