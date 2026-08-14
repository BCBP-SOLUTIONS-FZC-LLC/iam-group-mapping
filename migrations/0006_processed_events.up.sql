-- processed_events is the idempotency ledger for the TenantOffboarded
-- consumer. It is not tenant-facing through any API and is not subject to
-- Row-Level Security: event_id is a globally unique identifier minted by
-- the upstream producer, and the only reader/writer is the consumer
-- adapter itself.
CREATE TABLE processed_events (
    id           uuid NOT NULL PRIMARY KEY DEFAULT gen_random_uuid(),
    event_id     uuid NOT NULL,
    event_type   text NOT NULL,
    processed_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,

    CONSTRAINT processed_events_event_id_unique UNIQUE (event_id)
);

-- Backs the retention cleanup sweep (8-day retention per the LLD).
CREATE INDEX idx_processed_events_expires_at ON processed_events (expires_at);
