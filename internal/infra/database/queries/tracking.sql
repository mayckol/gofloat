-- name: InsertTrackingEntry :exec
INSERT INTO tracking_entries (
    id, cargo_id, vessel_id, latitude, longitude, facility_code, status_at_time, source, visibility,
    note, recorded_at, corrects_id, created_by
) VALUES (
    @id, @cargo_id, @vessel_id, @latitude, @longitude, @facility_code, @status_at_time, @source, @visibility,
    @note, @recorded_at, @corrects_id, @created_by
);

-- name: GetTrackingEntry :one
SELECT * FROM tracking_entries WHERE id = @id AND cargo_id = @cargo_id;

-- ListTrackingEntries pages through a cargo's entries, oldest first, after (after_recorded_at, after_id).
-- customer_only keeps the entries of the customer view (Q34): customer visibility and not corrected.
-- name: ListTrackingEntries :many
SELECT sqlc.embed(e), f.owner_client_id AS facility_owner_client_id, c.id AS corrected_by
FROM tracking_entries e
LEFT JOIN facilities f ON f.code = e.facility_code
LEFT JOIN tracking_entries c ON c.corrects_id = e.id
WHERE e.cargo_id = @cargo_id
  AND (e.recorded_at, e.id) > (@after_recorded_at::timestamptz, @after_id::uuid)
  AND (NOT @customer_only::boolean OR (e.visibility = 'customer' AND c.id IS NULL))
ORDER BY e.recorded_at, e.id
LIMIT @row_limit;

-- GetTransitWindow finds when the cargo left (its in_transit entry) and arrived (its delivered entry).
-- name: GetTransitWindow :one
SELECT s.vessel_id, s.recorded_at AS started_at, s.id AS started_id,
       s.latitude, s.longitude, s.facility_code, f.owner_client_id AS facility_owner_client_id,
       (SELECT d.recorded_at FROM tracking_entries d
        WHERE d.cargo_id = s.cargo_id AND d.source = 'status_change' AND d.status_at_time = 'delivered'
        LIMIT 1)::timestamptz AS ended_at
FROM tracking_entries s
LEFT JOIN facilities f ON f.code = s.facility_code
WHERE s.cargo_id = @cargo_id AND s.source = 'status_change' AND s.status_at_time = 'in_transit';

-- ListTransitPositions pages through the vessel's positions strictly after the cargo left and before it
-- arrived, oldest first. Each row carries the facility of the position before it in the window
-- (has_previous false for the first one), so the customer view can find arrivals and departures.
-- customer_only leaves out corrected positions, which the customer view never shows. Both joins on
-- corrects_id read vessel_positions_corrects_id_key; a NOT EXISTS there is planned as a hashed scan of
-- the whole table.
-- name: ListTransitPositions :many
SELECT sqlc.embed(p), f.owner_client_id AS facility_owner_client_id, c.id AS corrected_by,
       COALESCE(prev.found, false)::boolean AS has_previous, prev.facility_code AS previous_facility_code,
       prev.owner_client_id AS previous_facility_owner_client_id
FROM vessel_positions p
LEFT JOIN facilities f ON f.code = p.facility_code
LEFT JOIN vessel_positions c ON c.corrects_id = p.id
LEFT JOIN LATERAL (
    SELECT true AS found, q.facility_code, qf.owner_client_id
    FROM vessel_positions q
    LEFT JOIN facilities qf ON qf.code = q.facility_code
    LEFT JOIN vessel_positions qc ON qc.corrects_id = q.id
    WHERE q.vessel_id = p.vessel_id
      AND q.recorded_at > @started_at::timestamptz
      AND (q.recorded_at, q.id) < (p.recorded_at, p.id)
      AND (NOT @customer_only::boolean OR qc.id IS NULL)
    ORDER BY q.recorded_at DESC, q.id DESC
    LIMIT 1
) prev ON true
WHERE p.vessel_id = @vessel_id
  AND p.recorded_at > @started_at::timestamptz
  AND (sqlc.narg(ended_at)::timestamptz IS NULL OR p.recorded_at < sqlc.narg(ended_at)::timestamptz)
  AND (p.recorded_at, p.id) > (@after_recorded_at::timestamptz, @after_id::uuid)
  AND (NOT @customer_only::boolean OR c.id IS NULL)
ORDER BY p.recorded_at, p.id
LIMIT @row_limit;
