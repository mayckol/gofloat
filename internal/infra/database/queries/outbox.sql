-- name: InsertOutboxMessage :exec
INSERT INTO outbox (event_id, aggregate_id, type, payload, created_at, trace_context)
VALUES (@event_id, @aggregate_id, @type, @payload, @created_at, @trace_context);

-- name: ListUnpublishedOutbox :many
SELECT id, event_id, aggregate_id, type, payload, trace_context
FROM outbox
WHERE published_at IS NULL
ORDER BY id
LIMIT @max_rows;

-- name: MarkOutboxPublished :exec
UPDATE outbox SET published_at = @published_at WHERE id = ANY(@ids::bigint[]) AND published_at IS NULL;

-- DeleteAuditedOutbox removes one batch of rows that were published before @published_before and that
-- the audit holds (FR-37). Unpublished rows and rows missing from the audit stay.
-- name: DeleteAuditedOutbox :execrows
DELETE FROM outbox
WHERE id IN (
    SELECT o.id FROM outbox o
    WHERE o.published_at IS NOT NULL AND o.published_at < @published_before
      AND EXISTS (SELECT 1 FROM cargo_events e WHERE e.event_id = o.event_id)
    ORDER BY o.published_at
    LIMIT @max_rows
);

-- ListUnauditedOutbox returns published rows the audit misses, in id order, up to @through_id.
-- name: ListUnauditedOutbox :many
SELECT o.id, o.event_id, o.aggregate_id, o.type, o.payload, o.trace_context
FROM outbox o
WHERE o.published_at IS NOT NULL AND o.id > @after_id AND o.id <= @through_id
  AND NOT EXISTS (SELECT 1 FROM cargo_events e WHERE e.event_id = o.event_id)
ORDER BY o.id
LIMIT @max_rows;

-- OutboxLag reads only unpublished rows, through outbox_unpublished_idx.
-- name: OutboxLag :one
SELECT
    (SELECT count(*) FROM outbox WHERE published_at IS NULL)::bigint AS unpublished,
    (SELECT min(created_at) FROM outbox WHERE published_at IS NULL)::timestamptz AS oldest_unpublished;

-- OldestUnauditedOutbox anti-joins the whole outbox with the whole audit, so the worker runs it at most
-- once a minute (Q38).
-- name: OldestUnauditedOutbox :one
SELECT (SELECT o.published_at FROM outbox o
        WHERE o.published_at IS NOT NULL
          AND NOT EXISTS (SELECT 1 FROM cargo_events e WHERE e.event_id = o.event_id)
        ORDER BY o.published_at LIMIT 1)::timestamptz AS oldest_unaudited;

-- name: TryRelayLock :one
SELECT pg_try_advisory_lock(@lock_key::bigint);

-- name: ReleaseRelayLock :exec
SELECT pg_advisory_unlock(@lock_key::bigint);
