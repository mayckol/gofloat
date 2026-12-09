-- Facilities: where cargo is received and handed over (seaports, terminals, warehouses, depots).
-- Never deleted (Q21): a facility is deactivated instead, because history points to it. The code is
-- the primary key and never changes. owner_client_id null means public; set, the facility is that
-- client's private site. created_by, updated_by and deactivated_by hold the client id of the API key
-- that made the change (Q27); created_by and updated_by are null on the rows this migration writes.
CREATE TYPE facility_kind AS ENUM ('seaport', 'airport', 'terminal', 'warehouse', 'depot');

CREATE TABLE facilities (
    code text PRIMARY KEY
        CONSTRAINT facilities_code_format CHECK (code ~ '^[A-Z0-9][A-Z0-9-]{2,15}$'),
    unlocode text
        CONSTRAINT facilities_unlocode_format CHECK (unlocode ~ '^[A-Z]{2}[A-Z2-9]{3}$'),
    name text NOT NULL
        CONSTRAINT facilities_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    kind facility_kind NOT NULL,
    latitude numeric(9, 6) NOT NULL
        CONSTRAINT facilities_latitude_range CHECK (latitude BETWEEN -90 AND 90),
    longitude numeric(9, 6) NOT NULL
        CONSTRAINT facilities_longitude_range CHECK (longitude BETWEEN -180 AND 180),
    owner_client_id uuid
        CONSTRAINT facilities_owner_client_id_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    version bigint NOT NULL DEFAULT 1,
    deactivated_at timestamptz,
    deactivated_by uuid,
    created_at timestamptz NOT NULL,
    created_by uuid,
    updated_at timestamptz NOT NULL,
    updated_by uuid,
    CONSTRAINT facilities_deactivated_both_or_neither CHECK ((deactivated_at IS NULL) = (deactivated_by IS NULL))
);

-- Two active facilities never share a name, whatever its case.
CREATE UNIQUE INDEX facilities_active_name_key ON facilities (lower(name)) WHERE deactivated_at IS NULL;
-- A client's private facilities, and the foreign key from api_clients.
CREATE INDEX facilities_owner_client_id_code_idx ON facilities (owner_client_id, code);

-- Real seaports, public, by UN/LOCODE. Foreign keys and tests depend on them.
INSERT INTO facilities (code, unlocode, name, kind, latitude, longitude, created_at, updated_at)
SELECT v.code, v.code, v.name, 'seaport', v.latitude, v.longitude, now(), now()
FROM (VALUES
    ('NLRTM', 'Rotterdam', 51.948000, 4.142000),
    ('BEANR', 'Antwerp', 51.263000, 4.398000),
    ('DEHAM', 'Hamburg', 53.546000, 9.966000),
    ('GBFXT', 'Felixstowe', 51.956000, 1.305000),
    ('ESVLC', 'Valencia', 39.444000, -0.317000),
    ('ESALG', 'Algeciras', 36.128000, -5.437000),
    ('ITGOA', 'Genoa', 44.405000, 8.909000),
    ('GRPIR', 'Piraeus', 37.942000, 23.627000),
    ('AEJEA', 'Jebel Ali', 25.011000, 55.061000),
    ('SGSIN', 'Singapore', 1.264000, 103.840000),
    ('CNSHA', 'Shanghai', 31.230000, 121.474000),
    ('CNNGB', 'Ningbo-Zhoushan', 29.868000, 121.544000),
    ('HKHKG', 'Hong Kong', 22.287000, 114.157000),
    ('KRPUS', 'Busan', 35.104000, 129.042000),
    ('JPTYO', 'Tokyo', 35.618000, 139.784000),
    ('USLAX', 'Los Angeles', 33.737000, -118.262000),
    ('USNYC', 'New York', 40.684000, -74.044000),
    ('USHOU', 'Houston', 29.727000, -95.265000),
    ('BRSSZ', 'Santos', -23.960000, -46.330000),
    ('ZADUR', 'Durban', -29.871000, 31.026000)
) AS v (code, name, latitude, longitude);
