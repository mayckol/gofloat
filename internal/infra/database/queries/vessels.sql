-- Every read returns the owner of the vessel's facility too, so the service can hide another client's
-- private facility without one more query per vessel.

-- name: GetVessel :one
SELECT sqlc.embed(v), f.owner_client_id AS facility_owner_client_id
FROM vessels v
LEFT JOIN facilities f ON f.code = v.facility_code
WHERE v.id = $1;

-- LockVessel reads a vessel for a write, holding its row until the transaction ends.
-- name: LockVessel :one
SELECT * FROM vessels WHERE id = $1 FOR UPDATE;

-- ActiveVesselLoad sums all owners' active bookings after the caller has locked the vessel.
-- Sum in numeric first and convert to thousandths of a tonne without a floating-point cast.
-- name: ActiveVesselLoad :one
SELECT (COALESCE(SUM(weight_tonnes), 0) * 1000)::bigint AS load_milli_tonnes
FROM cargoes
WHERE vessel_id = @vessel_id
  AND status IN ('pending', 'in_transit')
  AND (sqlc.narg(exclude_cargo_id)::uuid IS NULL OR id <> sqlc.narg(exclude_cargo_id)::uuid);

-- ListVessels pages through the vessels in service, newest first, after the key (after_created_at, after_id).
-- name: ListVessels :many
SELECT sqlc.embed(v), f.owner_client_id AS facility_owner_client_id
FROM vessels v
LEFT JOIN facilities f ON f.code = v.facility_code
WHERE v.deleted_at IS NULL
  AND (v.created_at, v.id) < (@after_created_at::timestamptz, @after_id::uuid)
ORDER BY v.created_at DESC, v.id DESC
LIMIT @row_limit;

-- ListVesselsWithDeleted is ListVessels with the deleted vessels too.
-- name: ListVesselsWithDeleted :many
SELECT sqlc.embed(v), f.owner_client_id AS facility_owner_client_id
FROM vessels v
LEFT JOIN facilities f ON f.code = v.facility_code
WHERE (v.created_at, v.id) < (@after_created_at::timestamptz, @after_id::uuid)
ORDER BY v.created_at DESC, v.id DESC
LIMIT @row_limit;

-- name: InsertVessel :exec
INSERT INTO vessels (
    id, name, capacity_tonnes, latitude, longitude, facility_code,
    created_at, created_by, updated_at, updated_by
) VALUES (
    @id, @name, @capacity_tonnes, @latitude, @longitude, @facility_code,
    @created_at, @created_by, @created_at, @created_by
);

-- UpdateVessel writes every field that can change and the next version. The caller holds the row lock.
-- name: UpdateVessel :exec
UPDATE vessels SET
    name = @name,
    capacity_tonnes = @capacity_tonnes,
    latitude = @latitude,
    longitude = @longitude,
    facility_code = @facility_code,
    deleted_at = @deleted_at,
    deleted_by = @deleted_by,
    updated_at = @updated_at,
    updated_by = @updated_by,
    version = version + 1
WHERE id = @id;

-- name: InsertVesselPosition :exec
INSERT INTO vessel_positions (
    id, vessel_id, latitude, longitude, facility_code, recorded_at, corrects_id, note, created_by
) VALUES (
    @id, @vessel_id, @latitude, @longitude, @facility_code, @recorded_at, @corrects_id, @note, @created_by
);

-- name: GetVesselPosition :one
SELECT * FROM vessel_positions WHERE id = @id AND vessel_id = @vessel_id;

-- name: GetLatestVesselPosition :one
SELECT * FROM vessel_positions
WHERE vessel_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT 1;
