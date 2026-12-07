-- created_at comes from the caller, which computes expires_at from the same instant, so the
-- 90-day check never depends on the database clock. The key is stored only while its client is
-- active: FOR SHARE waits for a disable in progress and then sees it, so no row comes back for a
-- client that is unknown or disabled, even one disabled after the caller looked it up.
-- name: CreateAPIKey :one
INSERT INTO api_keys (key_id, env, client_id, secret_hash, created_at, expires_at, updated_at)
SELECT @key_id::text, @env::text, @client_id::uuid, @secret_hash::bytea, @created_at::timestamptz,
    @expires_at::timestamptz, @created_at::timestamptz
FROM api_clients
WHERE id = @client_id AND disabled_at IS NULL
FOR SHARE
RETURNING *;

-- name: GetAPIKey :one
SELECT * FROM api_keys WHERE key_id = $1;

-- RevokeAPIKey matches no row when the key is already revoked, so the first revoker stays.
-- name: RevokeAPIKey :one
UPDATE api_keys
SET revoked_at = now(), revoked_by = @revoked_by::text, updated_at = now()
WHERE key_id = @key_id AND revoked_at IS NULL
RETURNING *;

-- name: ListLiveAPIKeys :many
SELECT k.key_id, k.env, k.client_id, c.name AS client_name, c.role, k.secret_hash, k.expires_at
FROM api_keys AS k
JOIN api_clients AS c ON c.id = k.client_id
WHERE k.revoked_at IS NULL AND k.expires_at > now() AND c.disabled_at IS NULL;

-- One UPDATE for a whole batch. It leaves updated_at alone, and GREATEST keeps the latest use when
-- replicas write in any order. The two unnest calls run side by side, pairing the arrays by
-- position (sqlc does not know the two-argument unnest).
-- name: MarkAPIKeysUsed :exec
UPDATE api_keys AS k
SET last_used_at = GREATEST(k.last_used_at, u.used_at)
FROM (SELECT unnest(@key_ids::text[]) AS key_id, unnest(@used_ats::timestamptz[]) AS used_at) AS u
WHERE k.key_id = u.key_id;
