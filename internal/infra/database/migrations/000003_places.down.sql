-- Downgrading discards Places and its audit history. The author and its provenance
-- constraint remain on api_clients, which migration 000002 removes on a full down.
BEGIN;
DROP TABLE places;
DROP FUNCTION prevent_place_code_change();
DROP TYPE place_kind;
COMMIT;
