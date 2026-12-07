-- API clients (one role each) and their keys. Rows are never deleted: a client is disabled and a
-- key revoked instead, and the person who did it is kept. No trigger touches updated_at, so the
-- batched last_used_at write leaves it as it is.
CREATE TYPE api_role AS ENUM ('viewer', 'tracker', 'operator', 'fleet_admin', 'admin');

CREATE TABLE api_clients (
    id uuid PRIMARY KEY,
    name text NOT NULL
        CONSTRAINT api_clients_name_key UNIQUE
        CONSTRAINT api_clients_name_format CHECK (name ~ '^[a-z0-9-]{1,64}$'),
    role api_role NOT NULL,
    disabled_at timestamptz,
    disabled_by text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT api_clients_disabled_both_or_neither CHECK ((disabled_at IS NULL) = (disabled_by IS NULL))
);

CREATE TABLE api_keys (
    key_id text PRIMARY KEY
        CONSTRAINT api_keys_key_id_format CHECK (key_id ~ '^[0-9A-Za-z]{12}$'),
    env text NOT NULL
        CONSTRAINT api_keys_env_known CHECK (env IN ('live', 'test')),
    client_id uuid NOT NULL
        CONSTRAINT api_keys_client_id_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    secret_hash bytea NOT NULL
        CONSTRAINT api_keys_secret_hash_size CHECK (octet_length(secret_hash) = 32),
    created_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    revoked_by text,
    updated_at timestamptz NOT NULL,
    last_used_at timestamptz,
    CONSTRAINT api_keys_expires_after_created CHECK (expires_at > created_at),
    CONSTRAINT api_keys_ttl_at_most_90_days CHECK (expires_at <= created_at + interval '90 days'),
    CONSTRAINT api_keys_revoked_both_or_neither CHECK ((revoked_at IS NULL) = (revoked_by IS NULL))
);

-- The keys a client still holds, for the snapshot reload and a future per-client key list.
CREATE INDEX api_keys_client_id_unrevoked_idx ON api_keys (client_id) WHERE revoked_at IS NULL;
