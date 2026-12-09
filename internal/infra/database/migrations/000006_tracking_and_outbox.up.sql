-- A cargo's movement history (A4, Q34, Q35) and the outbox of its status events (Q8).
CREATE TYPE tracking_source AS ENUM ('created', 'manual', 'status_change', 'correction');
CREATE TYPE tracking_visibility AS ENUM ('internal', 'customer');

CREATE TABLE tracking_entries (
    id uuid PRIMARY KEY,
    cargo_id uuid NOT NULL CONSTRAINT tracking_entries_cargo_id_fkey REFERENCES cargoes (id) ON DELETE RESTRICT,
    vessel_id uuid NOT NULL CONSTRAINT tracking_entries_vessel_id_fkey REFERENCES vessels (id) ON DELETE RESTRICT,
    latitude numeric(9, 6)
        CONSTRAINT tracking_entries_latitude_range CHECK (latitude BETWEEN -90 AND 90),
    longitude numeric(9, 6)
        CONSTRAINT tracking_entries_longitude_range CHECK (longitude BETWEEN -180 AND 180),
    facility_code text
        CONSTRAINT tracking_entries_facility_code_fkey REFERENCES facilities (code) ON DELETE RESTRICT,
    status_at_time cargo_status NOT NULL,
    source tracking_source NOT NULL,
    visibility tracking_visibility NOT NULL,
    note text CONSTRAINT tracking_entries_note_length CHECK (char_length(note) BETWEEN 1 AND 500),
    recorded_at timestamptz NOT NULL,
    corrects_id uuid,
    created_by uuid NOT NULL CONSTRAINT tracking_entries_created_by_fkey REFERENCES api_clients (id) ON DELETE RESTRICT,
    -- The target of the composite key below: a correction points at an entry of its own cargo.
    CONSTRAINT tracking_entries_id_cargo_id_key UNIQUE (id, cargo_id),
    CONSTRAINT tracking_entries_corrects_same_cargo_fkey FOREIGN KEY (corrects_id, cargo_id)
        REFERENCES tracking_entries (id, cargo_id) ON DELETE RESTRICT,
    -- A stored location always has both coordinates; an automatic entry has none when the vessel had none.
    CONSTRAINT tracking_entries_coordinates_pair CHECK ((latitude IS NULL) = (longitude IS NULL)),
    CONSTRAINT tracking_entries_facility_has_coordinates CHECK (facility_code IS NULL OR latitude IS NOT NULL),
    CONSTRAINT tracking_entries_reported_has_location CHECK (source NOT IN ('manual', 'correction') OR latitude IS NOT NULL),
    CONSTRAINT tracking_entries_correction_has_target CHECK ((source = 'correction') = (corrects_id IS NOT NULL)),
    CONSTRAINT tracking_entries_correction_has_note CHECK (corrects_id IS NULL OR note IS NOT NULL)
);

-- The history in order; finding a cargo's in_transit and delivered entries.
CREATE INDEX tracking_entries_cargo_id_recorded_at_id_idx ON tracking_entries (cargo_id, recorded_at, id);
-- An entry is corrected at most once.
CREATE UNIQUE INDEX tracking_entries_corrects_id_key ON tracking_entries (corrects_id) WHERE corrects_id IS NOT NULL;

CREATE TRIGGER tracking_entries_add_only
    BEFORE UPDATE OR DELETE ON tracking_entries
    FOR EACH ROW EXECUTE FUNCTION reject_add_only_change();
CREATE TRIGGER tracking_entries_no_truncate
    BEFORE TRUNCATE ON tracking_entries
    FOR EACH STATEMENT EXECUTE FUNCTION reject_add_only_change();

-- Written in the transaction of each status change; the relay publishes rows in id order.
CREATE TABLE outbox (
    id bigserial PRIMARY KEY,
    event_id uuid NOT NULL CONSTRAINT outbox_event_id_key UNIQUE,
    aggregate_id uuid NOT NULL,
    type text NOT NULL,
    payload jsonb NOT NULL,
    created_at timestamptz NOT NULL,
    published_at timestamptz
);

CREATE INDEX outbox_unpublished_idx ON outbox (id) WHERE published_at IS NULL;
