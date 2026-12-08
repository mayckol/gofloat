BEGIN;

LOCK TABLE api_clients IN ACCESS EXCLUSIVE MODE;

CREATE TYPE logistics_site_kind AS ENUM ('seaport', 'airport', 'terminal', 'warehouse', 'depot');

CREATE TABLE logistics_sites (
    code varchar(16) PRIMARY KEY
        CONSTRAINT logistics_sites_code_format CHECK (code ~ '^[A-Z0-9][A-Z0-9-]{2,15}$'),
    unlocode char(5)
        CONSTRAINT logistics_sites_unlocode_format CHECK (unlocode ~ '^[A-Z]{2}[A-Z2-9]{3}$'),
    -- Bound the size of lower(name) in the active-name B-tree index.
    name text NOT NULL
        CONSTRAINT logistics_sites_name_length CHECK (char_length(name) <= 200),
    kind logistics_site_kind NOT NULL,
    latitude numeric(9,6) NOT NULL
        CONSTRAINT logistics_sites_latitude_range CHECK (latitude BETWEEN -90 AND 90),
    longitude numeric(9,6) NOT NULL
        CONSTRAINT logistics_sites_longitude_range CHECK (longitude BETWEEN -180 AND 180),
    owner_client_id uuid REFERENCES api_clients (id) ON DELETE RESTRICT,
    version integer NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    created_by uuid NOT NULL REFERENCES api_clients (id) ON DELETE RESTRICT,
    updated_by uuid NOT NULL REFERENCES api_clients (id) ON DELETE RESTRICT,
    deactivated_at timestamptz,
    deactivated_by uuid REFERENCES api_clients (id) ON DELETE RESTRICT,
    CONSTRAINT logistics_sites_public_code_matches_unlocode CHECK (
        owner_client_id IS NOT NULL OR (unlocode IS NOT NULL AND code = unlocode::text)
    ),
    CONSTRAINT logistics_sites_deactivated_both_or_neither CHECK ((deactivated_at IS NULL) = (deactivated_by IS NULL))
);

DO $$
DECLARE
    author_id CONSTANT uuid := '019af0d0-0000-7000-8000-000000000020';
    author_name CONSTANT text := 'system-logistics-sites-catalog';
    author_role CONSTANT api_role := 'viewer';
    author_disabled_by CONSTANT text := 'migration:000003_logistics_sites';
    inserted_ports bigint;
BEGIN
    IF NOT EXISTS (
        SELECT FROM pg_constraint
        WHERE conrelid = 'api_clients'::regclass
            AND conname = 'api_clients_logistics_sites_catalog_author'
    ) THEN
        INSERT INTO api_clients (id, name, role, disabled_at, disabled_by)
        VALUES (author_id, author_name, author_role, now(), author_disabled_by);

        -- Only this transaction installs the provenance constraint, which survives a logistics site downgrade.
        EXECUTE format($constraint$
            ALTER TABLE api_clients ADD CONSTRAINT api_clients_logistics_sites_catalog_author CHECK (
                (id <> %1$L AND name <> %2$L)
                OR (id = %1$L AND name = %2$L AND role = %3$L AND disabled_at IS NOT NULL
                    AND disabled_by IS NOT DISTINCT FROM %4$L)
            )
        $constraint$, author_id, author_name, author_role, author_disabled_by);
    ELSIF NOT EXISTS (
        SELECT FROM api_clients
        WHERE id = author_id AND name = author_name AND role = author_role
            AND disabled_at IS NOT NULL AND disabled_by = author_disabled_by
    ) OR EXISTS (
        SELECT FROM api_keys WHERE client_id = author_id
    ) THEN
        RAISE EXCEPTION 'retained logistics site catalog author is missing, mismatched or has keys';
    END IF;

    INSERT INTO logistics_sites (code, unlocode, name, kind, latitude, longitude, created_by, updated_by)
    SELECT port.code, port.code, port.name, 'seaport', port.latitude, port.longitude, author_id, author_id
    FROM (VALUES
        ('AUMEL', 'Melbourne',       -37.841,  144.908),
        ('BEANR', 'Antwerp',          51.280,    4.329),
        ('BRSSZ', 'Santos',          -23.959,  -46.308),
        ('CAVAN', 'Vancouver',        49.289, -123.104),
        ('CNSHA', 'Shanghai',         30.630,  122.065),
        ('CNYTN', 'Yantian',          22.571,  114.274),
        ('DEHAM', 'Hamburg',          53.525,    9.939),
        ('ESVLC', 'Valencia',         39.442,   -0.319),
        ('GBFXT', 'Felixstowe',       51.945,    1.312),
        ('HKHKG', 'Hong Kong',        22.335,  114.126),
        ('INNSA', 'Nhava Sheva',      18.950,   72.949),
        ('JPYOK', 'Yokohama',         35.449,  139.677),
        ('KRPUS', 'Busan',            35.078,  128.793),
        ('MAPTM', 'Tanger Med',       35.890,   -5.503),
        ('MYTPP', 'Tanjung Pelepas',   1.359,  103.554),
        ('NLRTM', 'Rotterdam',        51.956,    4.055),
        ('SGSIN', 'Singapore',         1.265,  103.817),
        ('USLAX', 'Los Angeles',      33.739, -118.265),
        ('USNYC', 'New York',         40.665,  -74.141),
        ('ZADUR', 'Durban',          -29.877,   31.031)
    ) AS port (code, name, latitude, longitude);

    GET DIAGNOSTICS inserted_ports = ROW_COUNT;
    IF inserted_ports <> 20 THEN
        RAISE EXCEPTION 'Logistics site migration inserted % seaports, expected 20', inserted_ports;
    END IF;
END;
$$;

CREATE UNIQUE INDEX logistics_sites_active_name_key ON logistics_sites (lower(name)) WHERE deactivated_at IS NULL;
CREATE INDEX logistics_sites_owner_code_idx ON logistics_sites (owner_client_id, code);

CREATE FUNCTION prevent_logistics_site_code_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'logistics site code is immutable'
        USING ERRCODE = 'check_violation', CONSTRAINT = 'logistics_sites_code_immutable';
END;
$$;

CREATE TRIGGER logistics_sites_code_immutable
    AFTER UPDATE ON logistics_sites FOR EACH ROW
    WHEN (OLD.code IS DISTINCT FROM NEW.code)
    EXECUTE FUNCTION prevent_logistics_site_code_change();

COMMIT;
