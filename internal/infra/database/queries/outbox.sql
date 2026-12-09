-- name: InsertOutboxMessage :exec
INSERT INTO outbox (event_id, aggregate_id, type, payload, created_at)
VALUES (@event_id, @aggregate_id, @type, @payload, @created_at);
