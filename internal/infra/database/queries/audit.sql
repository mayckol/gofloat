-- name: InsertCargoEvent :execrows
INSERT INTO cargo_events (event_id, cargo_id, old_status, new_status, occurred_at, received_at)
VALUES (@event_id, @cargo_id, @old_status, @new_status, @occurred_at, @received_at)
ON CONFLICT (event_id) DO NOTHING;
