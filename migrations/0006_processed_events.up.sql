-- processed_events is the idempotency ledger for the TenantOffboarded
-- consumer. It is not tenant-facing through any API and is not subject to
-- Row-Level Security: event_id is a globally unique identifier minted by
-- the upstream producer, and the only reader/writer is the consumer
-- adapter itself.
--
-- Composite PRIMARY KEY (event_id, consumer) — identical shape to every
-- other IAM consumer's own processed_events table (e.g.
-- iam-org-membership's), so that a second consumer type ever added on this
-- queue in the future dedups independently rather than colliding on a
-- shared event_id-only key. This service has exactly one consumer today
-- (see consumerName in processed_events_repository.go), so the composite
-- key is currently equivalent in practice to the old single-column
-- UNIQUE(event_id) — it is added for that future-proofing, not because a
-- second consumer exists yet.
--
-- event_id is `uuid`, not `text` — a deliberate, documented departure from
-- the literal shape other IAM consumers use: this service's event ids are
-- always genuine UUIDs (validated via uuid.Parse before ever reaching this
-- store — see offboarding_consumer.go), so the stronger column type is
-- strictly more correct here, not a drift.
--
-- No event_type or expires_at column: retention is enforced by batched-
-- delete pruning against processed_at at cleanup time (8 days, see
-- ProcessedEventsRepository.CleanupExpired), not a precomputed per-row
-- expiry — again mirroring every other IAM consumer's own convention.
CREATE TABLE processed_events (
    event_id     uuid        NOT NULL,
    consumer     text        NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT processed_events_pkey PRIMARY KEY (event_id, consumer)
);

-- Backs the retention cleanup sweep (8-day retention per the LLD).
CREATE INDEX idx_processed_events_processed_at ON processed_events (processed_at);
