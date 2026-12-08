-- name: GetVisiblePlace :one
SELECT * FROM places
WHERE code = sqlc.arg(code)
  AND (sqlc.arg(internal_read)::boolean OR owner_client_id IS NULL OR owner_client_id = sqlc.arg(client_id))
  AND (sqlc.arg(include_inactive)::boolean OR deactivated_at IS NULL);

-- name: LockVisiblePlace :one
SELECT * FROM places
WHERE code = sqlc.arg(code)
  AND (sqlc.arg(internal_read)::boolean OR owner_client_id IS NULL OR owner_client_id = sqlc.arg(client_id))
FOR SHARE;

-- name: ListAllPlaces :many
SELECT * FROM places
WHERE code > sqlc.arg(after_code)
  AND (sqlc.narg(kind)::place_kind IS NULL OR kind = sqlc.narg(kind))
  AND (sqlc.arg(include_inactive)::boolean OR deactivated_at IS NULL)
ORDER BY code
LIMIT sqlc.arg(page_size);

-- name: ListClientPlaces :many
-- Each branch can seek by (owner_client_id, code) and stop after one page.
SELECT * FROM (
    (SELECT public_place.* FROM places AS public_place
     WHERE public_place.owner_client_id IS NULL AND public_place.code > sqlc.arg(after_code)
       AND (sqlc.narg(kind)::place_kind IS NULL OR public_place.kind = sqlc.narg(kind))
       AND (sqlc.arg(include_inactive)::boolean OR public_place.deactivated_at IS NULL)
     ORDER BY public_place.code LIMIT sqlc.arg(page_size))
    UNION ALL
    (SELECT owned_place.* FROM places AS owned_place
     WHERE owned_place.owner_client_id = sqlc.arg(client_id) AND owned_place.code > sqlc.arg(after_code)
       AND (sqlc.narg(kind)::place_kind IS NULL OR owned_place.kind = sqlc.narg(kind))
       AND (sqlc.arg(include_inactive)::boolean OR owned_place.deactivated_at IS NULL)
     ORDER BY owned_place.code LIMIT sqlc.arg(page_size))
) AS visible_places
ORDER BY visible_places.code
LIMIT sqlc.arg(page_size);

-- name: InsertPlace :one
INSERT INTO places (code, unlocode, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
VALUES (sqlc.arg(code), sqlc.narg(unlocode), sqlc.arg(name), sqlc.arg(kind),
        sqlc.arg(latitude), sqlc.arg(longitude), sqlc.narg(owner_client_id), sqlc.arg(actor_id), sqlc.arg(actor_id))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: PlaceCodeExists :one
SELECT EXISTS (SELECT 1 FROM places WHERE code = $1);

-- name: LockPlace :one
SELECT * FROM places WHERE code = $1 FOR UPDATE;

-- name: UpdatePlace :one
UPDATE places SET name = sqlc.arg(name), kind = sqlc.arg(kind),
    latitude = sqlc.arg(latitude), longitude = sqlc.arg(longitude),
    updated_by = sqlc.arg(actor_id), updated_at = statement_timestamp(), version = version + 1
WHERE code = sqlc.arg(code) AND version = sqlc.arg(expected_version)
RETURNING *;

-- name: SetPlaceActive :one
UPDATE places SET
    deactivated_at = CASE WHEN sqlc.arg(active)::boolean THEN NULL ELSE statement_timestamp() END,
    deactivated_by = CASE WHEN sqlc.arg(active)::boolean THEN NULL ELSE sqlc.arg(actor_id)::uuid END,
    updated_by = sqlc.arg(actor_id), updated_at = statement_timestamp(), version = version + 1
WHERE code = sqlc.arg(code) AND version = sqlc.arg(expected_version)
RETURNING *;
