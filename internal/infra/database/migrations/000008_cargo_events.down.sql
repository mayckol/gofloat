DROP INDEX outbox_published_at_idx;
ALTER TABLE outbox DROP COLUMN trace_context;
DROP TABLE cargo_events;
