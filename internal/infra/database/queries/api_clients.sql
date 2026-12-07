-- name: CreateAPIClient :one
INSERT INTO api_clients (id, name, role) VALUES ($1, $2, $3) RETURNING *;

-- name: GetAPIClientByName :one
SELECT * FROM api_clients WHERE name = $1;

-- DisableAPIClient matches no row when the client is already disabled, so the first disabler stays.
-- name: DisableAPIClient :one
UPDATE api_clients
SET disabled_at = now(), disabled_by = @disabled_by::text, updated_at = now()
WHERE name = @name AND disabled_at IS NULL
RETURNING *;
