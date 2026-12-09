CREATE TYPE cargo_status AS ENUM ('pending', 'in_transit', 'delivered', 'cancelled');

CREATE TABLE cargoes (
    id uuid PRIMARY KEY,
    description text NOT NULL
        CONSTRAINT cargoes_description_length CHECK (char_length(description) BETWEEN 1 AND 500),
    weight_tonnes numeric(12, 3) NOT NULL
        CONSTRAINT cargoes_weight_positive CHECK (weight_tonnes > 0 AND weight_tonnes <> 'NaN'::numeric),
    status cargo_status NOT NULL DEFAULT 'pending',
    vessel_id uuid NOT NULL
        CONSTRAINT cargoes_vessel_id_fkey REFERENCES vessels (id) ON DELETE RESTRICT,
    origin_latitude numeric(9, 6)
        CONSTRAINT cargoes_origin_latitude_range CHECK (origin_latitude BETWEEN -90 AND 90),
    origin_longitude numeric(9, 6)
        CONSTRAINT cargoes_origin_longitude_range CHECK (origin_longitude BETWEEN -180 AND 180),
    origin_facility_code text
        CONSTRAINT cargoes_origin_facility_code_fkey REFERENCES facilities (code) ON DELETE RESTRICT,
    destination_latitude numeric(9, 6)
        CONSTRAINT cargoes_destination_latitude_range CHECK (destination_latitude BETWEEN -90 AND 90),
    destination_longitude numeric(9, 6)
        CONSTRAINT cargoes_destination_longitude_range CHECK (destination_longitude BETWEEN -180 AND 180),
    destination_facility_code text
        CONSTRAINT cargoes_destination_facility_code_fkey REFERENCES facilities (code) ON DELETE RESTRICT,
    owner_client_id uuid NOT NULL
        CONSTRAINT cargoes_owner_client_id_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL,
    created_by uuid NOT NULL
        CONSTRAINT cargoes_created_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    updated_at timestamptz NOT NULL,
    updated_by uuid NOT NULL
        CONSTRAINT cargoes_updated_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    -- Both endpoints store a coordinate pair, including when a facility was supplied (A6).
    CONSTRAINT cargoes_origin_coordinates_both_or_neither
        CHECK ((origin_latitude IS NULL) = (origin_longitude IS NULL)),
    CONSTRAINT cargoes_origin_coordinates_required CHECK (origin_latitude IS NOT NULL OR origin_longitude IS NOT NULL),
    CONSTRAINT cargoes_destination_coordinates_both_or_neither
        CHECK ((destination_latitude IS NULL) = (destination_longitude IS NULL)),
    CONSTRAINT cargoes_destination_coordinates_required
        CHECK (destination_latitude IS NOT NULL OR destination_longitude IS NOT NULL)
);

CREATE INDEX cargoes_created_at_id_idx ON cargoes (created_at, id);
CREATE INDEX cargoes_status_created_at_id_idx ON cargoes (status, created_at, id);
CREATE INDEX cargoes_vessel_id_created_at_id_idx ON cargoes (vessel_id, created_at, id);
CREATE INDEX cargoes_owner_client_id_created_at_id_idx ON cargoes (owner_client_id, created_at, id);
CREATE INDEX cargoes_owner_client_id_status_created_at_id_idx ON cargoes (owner_client_id, status, created_at, id);
CREATE INDEX cargoes_active_vessel_weight_idx ON cargoes (vessel_id) INCLUDE (weight_tonnes)
    WHERE status IN ('pending', 'in_transit');

CREATE FUNCTION reject_cargo_owner_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'cargo owner cannot change'
        USING ERRCODE = 'check_violation', CONSTRAINT = 'cargoes_owner_immutable';
END;
$$;

CREATE TRIGGER cargoes_owner_immutable
    AFTER UPDATE ON cargoes
    FOR EACH ROW WHEN (OLD.owner_client_id IS DISTINCT FROM NEW.owner_client_id)
    EXECUTE FUNCTION reject_cargo_owner_change();
