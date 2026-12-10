-- cargo_events: the permanent audit of status events, written by the Kafka consumer. One row per
-- event_id, however often Kafka delivers it. Add-only, like the other history tables.
CREATE TABLE cargo_events (
    event_id uuid NOT NULL CONSTRAINT cargo_events_event_id_key UNIQUE,
    cargo_id uuid NOT NULL,
    old_status cargo_status NOT NULL,
    new_status cargo_status NOT NULL,
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL
);

CREATE TRIGGER cargo_events_add_only
    BEFORE UPDATE OR DELETE ON cargo_events
    FOR EACH ROW EXECUTE FUNCTION reject_add_only_change();
CREATE TRIGGER cargo_events_no_truncate
    BEFORE TRUNCATE ON cargo_events
    FOR EACH STATEMENT EXECUTE FUNCTION reject_add_only_change();

-- The W3C trace context of the request that changed the status, so the relay's publish and the
-- consumer's insert join that request's trace.
ALTER TABLE outbox ADD COLUMN trace_context jsonb NOT NULL DEFAULT '{}';

-- Cleanup (FR-37) walks published rows by publication time.
CREATE INDEX outbox_published_at_idx ON outbox (published_at) WHERE published_at IS NOT NULL;
