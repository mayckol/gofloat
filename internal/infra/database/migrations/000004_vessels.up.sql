-- Vessels and their add-only position log (Q19, A3, A4, A6). created_by, updated_by, deleted_by hold
-- the client id of the API key that made the change (Q27).
CREATE TABLE vessels (
    id uuid PRIMARY KEY,
    name text NOT NULL
        CONSTRAINT vessels_name_format CHECK (char_length(name) BETWEEN 1 AND 100 AND name = btrim(name)),
    capacity_tonnes numeric(12, 3) NOT NULL
        CONSTRAINT vessels_capacity_range CHECK (capacity_tonnes > 0 AND capacity_tonnes <= 1000000),
    latitude numeric(9, 6)
        CONSTRAINT vessels_latitude_range CHECK (latitude BETWEEN -90 AND 90),
    longitude numeric(9, 6)
        CONSTRAINT vessels_longitude_range CHECK (longitude BETWEEN -180 AND 180),
    facility_code text
        CONSTRAINT vessels_facility_code_fkey REFERENCES facilities (code) ON DELETE RESTRICT,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL,
    created_by uuid NOT NULL CONSTRAINT vessels_created_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    updated_at timestamptz NOT NULL,
    updated_by uuid NOT NULL CONSTRAINT vessels_updated_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    deleted_at timestamptz,
    deleted_by uuid CONSTRAINT vessels_deleted_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    CONSTRAINT vessels_coordinates_both_or_neither CHECK ((latitude IS NULL) = (longitude IS NULL)),
    CONSTRAINT vessels_facility_has_coordinates CHECK (facility_code IS NULL OR latitude IS NOT NULL),
    CONSTRAINT vessels_deleted_both_or_neither CHECK ((deleted_at IS NULL) = (deleted_by IS NULL))
);

-- A deleted ship's name can be reused (A3, A11).
CREATE UNIQUE INDEX vessels_active_name_key ON vessels (lower(name)) WHERE deleted_at IS NULL;
-- GET /vessels: newest first, deleted ships hidden.
CREATE INDEX vessels_created_at_id_idx ON vessels (created_at, id) WHERE deleted_at IS NULL;

CREATE TABLE vessel_positions (
    id uuid PRIMARY KEY,
    vessel_id uuid NOT NULL CONSTRAINT vessel_positions_vessel_id_fkey REFERENCES vessels (id) ON DELETE RESTRICT,
    latitude numeric(9, 6) NOT NULL
        CONSTRAINT vessel_positions_latitude_range CHECK (latitude BETWEEN -90 AND 90),
    longitude numeric(9, 6) NOT NULL
        CONSTRAINT vessel_positions_longitude_range CHECK (longitude BETWEEN -180 AND 180),
    facility_code text
        CONSTRAINT vessel_positions_facility_code_fkey REFERENCES facilities (code) ON DELETE RESTRICT,
    recorded_at timestamptz NOT NULL,
    corrects_id uuid,
    note text CONSTRAINT vessel_positions_note_length CHECK (char_length(note) BETWEEN 1 AND 500),
    created_by uuid NOT NULL CONSTRAINT vessel_positions_created_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    -- The target of the composite key below: a correction points at a position of its own vessel.
    CONSTRAINT vessel_positions_id_vessel_id_key UNIQUE (id, vessel_id),
    CONSTRAINT vessel_positions_corrects_same_vessel_fkey FOREIGN KEY (corrects_id, vessel_id)
        REFERENCES vessel_positions (id, vessel_id) ON DELETE RESTRICT,
    CONSTRAINT vessel_positions_correction_has_note CHECK (corrects_id IS NULL OR note IS NOT NULL)
);

-- A vessel's log in order, and its latest position.
CREATE INDEX vessel_positions_vessel_id_recorded_at_id_idx ON vessel_positions (vessel_id, recorded_at, id);
-- A position is corrected at most once.
CREATE UNIQUE INDEX vessel_positions_corrects_id_key ON vessel_positions (corrects_id) WHERE corrects_id IS NOT NULL;

-- Add-only tables (A4): rows can be inserted, never changed or removed. Tracking entries reuse it.
CREATE FUNCTION reject_add_only_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% on % is not allowed: its rows are add-only', TG_OP, TG_TABLE_NAME
        USING ERRCODE = 'insufficient_privilege';
END;
$$;

CREATE TRIGGER vessel_positions_add_only
    BEFORE UPDATE OR DELETE ON vessel_positions
    FOR EACH ROW EXECUTE FUNCTION reject_add_only_change();
CREATE TRIGGER vessel_positions_no_truncate
    BEFORE TRUNCATE ON vessel_positions
    FOR EACH STATEMENT EXECUTE FUNCTION reject_add_only_change();
