-- name: GetFacility :one
SELECT * FROM facilities WHERE code = $1;

-- name: InsertFacility :one
INSERT INTO facilities (
    code, unlocode, name, kind, latitude, longitude, owner_client_id,
    created_at, created_by, updated_at, updated_by
) VALUES (
    @code, @unlocode, @name, @kind, @latitude, @longitude, @owner_client_id,
    @created_at, @created_by, @created_at, @created_by
)
RETURNING *;
