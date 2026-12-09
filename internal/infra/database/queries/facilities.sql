-- name: GetFacility :one
SELECT * FROM facilities WHERE code = $1;

-- name: LockFacilityForShare :one
SELECT * FROM facilities WHERE code = $1 FOR SHARE;

-- name: InsertFacility :one
INSERT INTO facilities (
    code, unlocode, name, kind, latitude, longitude, owner_client_id,
    created_at, created_by, updated_at, updated_by
) VALUES (
    @code, @unlocode, @name, @kind, @latitude, @longitude, @owner_client_id,
    @created_at, @created_by, @created_at, @created_by
)
RETURNING *;

-- ListFacilities pages through facilities by code. A null client_id lists every owner's facilities;
-- set, only the public ones and that client's own.
-- name: ListFacilities :many
SELECT * FROM facilities
WHERE code > @after_code
  AND (sqlc.narg(kind)::facility_kind IS NULL OR kind = sqlc.narg(kind)::facility_kind)
  AND (@include_inactive::boolean OR deactivated_at IS NULL)
  AND (sqlc.narg(client_id)::uuid IS NULL OR owner_client_id IS NULL OR owner_client_id = sqlc.narg(client_id)::uuid)
ORDER BY code
LIMIT @row_limit;

-- UpdateFacility writes every field that can change, only at the expected version, and moves the
-- version on by one. No row back means the facility changed since it was read.
-- name: UpdateFacility :one
UPDATE facilities SET
    name = @name,
    kind = @kind,
    latitude = @latitude,
    longitude = @longitude,
    deactivated_at = @deactivated_at,
    deactivated_by = @deactivated_by,
    updated_at = @updated_at,
    updated_by = @updated_by,
    version = version + 1
WHERE code = @code AND version = @expected_version
RETURNING *;
