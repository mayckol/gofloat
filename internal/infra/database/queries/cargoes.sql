-- name: GetCargo :one
SELECT sqlc.embed(c), a.role AS owner_role
FROM cargoes c
JOIN api_clients a ON a.id = c.owner_client_id
WHERE c.id = @id
  AND (sqlc.narg(scope_owner_id)::uuid IS NULL OR c.owner_client_id = sqlc.narg(scope_owner_id)::uuid);

-- LockCargo takes a lock on the cargo row only. The owner supplies the role for facility visibility.
-- name: LockCargo :one
SELECT sqlc.embed(c), a.role AS owner_role
FROM cargoes c
JOIN api_clients a ON a.id = c.owner_client_id
WHERE c.id = @id
  AND (sqlc.narg(scope_owner_id)::uuid IS NULL OR c.owner_client_id = sqlc.narg(scope_owner_id)::uuid)
FOR UPDATE OF c;

-- name: ListCargoes :many
SELECT sqlc.embed(c), a.role AS owner_role
FROM cargoes c
JOIN api_clients a ON a.id = c.owner_client_id
WHERE (sqlc.narg(scope_owner_id)::uuid IS NULL OR c.owner_client_id = sqlc.narg(scope_owner_id)::uuid)
  AND (sqlc.narg(status)::cargo_status IS NULL OR c.status = sqlc.narg(status)::cargo_status)
  AND (sqlc.narg(vessel_id)::uuid IS NULL OR c.vessel_id = sqlc.narg(vessel_id)::uuid)
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL
       OR (c.created_at, c.id) < (sqlc.narg(after_created_at)::timestamptz, @after_id::uuid))
ORDER BY c.created_at DESC, c.id DESC
LIMIT @row_limit;

-- name: InsertCargo :one
INSERT INTO cargoes (
    id, description, weight_tonnes, vessel_id,
    origin_latitude, origin_longitude, origin_facility_code,
    destination_latitude, destination_longitude, destination_facility_code,
    owner_client_id, created_at, created_by, updated_at, updated_by
) VALUES (
    @id, @description, @weight_tonnes, @vessel_id,
    @origin_latitude, @origin_longitude, @origin_facility_code,
    @destination_latitude, @destination_longitude, @destination_facility_code,
    @actor_client_id, @created_at, @actor_client_id, @created_at, @actor_client_id
)
RETURNING sqlc.embed(cargoes),
    (SELECT a.role FROM api_clients a WHERE a.id = cargoes.owner_client_id)::api_role AS owner_role;

-- name: UpdateCargo :one
UPDATE cargoes SET
    description = @description,
    weight_tonnes = @weight_tonnes,
    status = @status,
    vessel_id = @vessel_id,
    origin_latitude = @origin_latitude,
    origin_longitude = @origin_longitude,
    origin_facility_code = @origin_facility_code,
    destination_latitude = @destination_latitude,
    destination_longitude = @destination_longitude,
    destination_facility_code = @destination_facility_code,
    updated_at = @updated_at,
    updated_by = @actor_client_id,
    version = version + 1
WHERE cargoes.id = @id AND cargoes.version = @expected_version
  AND (sqlc.narg(scope_owner_id)::uuid IS NULL OR cargoes.owner_client_id = sqlc.narg(scope_owner_id)::uuid)
RETURNING sqlc.embed(cargoes),
    (SELECT a.role FROM api_clients a WHERE a.id = cargoes.owner_client_id)::api_role AS owner_role;
