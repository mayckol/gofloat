-- name: CurrentLockTimeout :one
SELECT current_setting('lock_timeout')::text;

-- name: SetLocalLockTimeout :exec
SELECT set_config('lock_timeout', @timeout::text, true);

-- ClaimIdempotencyKey takes the key for this transaction. An expired row counts as absent and is taken
-- over; a live row returns no row. A claim another transaction holds makes this one wait on the key.
-- name: ClaimIdempotencyKey :one
INSERT INTO idempotency_keys (client_id, method, path, key, request_hash, created_at, expires_at)
VALUES (@client_id, @method, @path, @key, @request_hash, @created_at, @expires_at)
ON CONFLICT (client_id, method, path, key) DO UPDATE
SET request_hash = EXCLUDED.request_hash, response_status = NULL, response_headers = NULL, response_body = NULL,
    created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at
WHERE idempotency_keys.expires_at <= EXCLUDED.created_at
RETURNING created_at;

-- name: GetIdempotencyKey :one
SELECT request_hash, response_status, response_headers, response_body
FROM idempotency_keys
WHERE client_id = @client_id AND method = @method AND path = @path AND key = @key;

-- name: StoreIdempotentResponse :exec
UPDATE idempotency_keys
SET response_status = @response_status, response_headers = @response_headers, response_body = @response_body
WHERE client_id = @client_id AND method = @method AND path = @path AND key = @key;

-- name: DeleteExpiredIdempotencyKeys :execrows
DELETE FROM idempotency_keys WHERE expires_at <= @now;
