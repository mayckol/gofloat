-- Downgrading discards the logistics site catalog and its audit history. The author and its provenance
-- constraint remain on api_clients, which migration 000002 removes on a full down.
BEGIN;
DROP TABLE logistics_sites;
DROP FUNCTION prevent_logistics_site_code_change();
DROP TYPE logistics_site_kind;
COMMIT;
