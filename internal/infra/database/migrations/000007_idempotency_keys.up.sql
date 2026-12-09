-- Idempotency keys (Q16): the successful answer of POST /cargoes or POST /cargoes/{id}/tracking, kept
-- 24 h so a retry with the same key replays it. Written in the transaction of the resource it created,
-- so a request that fails or never commits leaves no key. Technical data: the worker deletes expired rows.
CREATE TABLE idempotency_keys (
    client_id uuid NOT NULL CONSTRAINT idempotency_keys_client_id_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    method text NOT NULL,
    path text NOT NULL,
    key text NOT NULL CONSTRAINT idempotency_keys_key_format CHECK (key ~ '^[ -~]{1,255}$'),
    request_hash bytea NOT NULL CONSTRAINT idempotency_keys_request_hash_length CHECK (octet_length(request_hash) = 32),
    -- Null only inside the claiming transaction, between the claim and its last statement.
    response_status integer,
    response_headers jsonb,
    response_body jsonb,
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    -- The client, not the API key: a retry after a key rotation still matches.
    CONSTRAINT idempotency_keys_pkey PRIMARY KEY (client_id, method, path, key)
);

CREATE INDEX idempotency_keys_expires_at_idx ON idempotency_keys (expires_at);
