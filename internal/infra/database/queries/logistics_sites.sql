-- name: GetVisibleLogisticsSite :one
SELECT * FROM logistics_sites
WHERE code = sqlc.arg(code)
  AND (sqlc.arg(internal_read)::boolean OR owner_client_id IS NULL OR owner_client_id = sqlc.arg(client_id))
  AND (sqlc.arg(include_inactive)::boolean OR deactivated_at IS NULL);

-- name: LockVisibleLogisticsSite :one
SELECT * FROM logistics_sites
WHERE code = sqlc.arg(code)
  AND (sqlc.arg(internal_read)::boolean OR owner_client_id IS NULL OR owner_client_id = sqlc.arg(client_id))
FOR SHARE;

-- name: ListAllLogisticsSites :many
SELECT * FROM logistics_sites
WHERE code > sqlc.arg(after_code)
  AND (sqlc.narg(kind)::logistics_site_kind IS NULL OR kind = sqlc.narg(kind))
  AND (sqlc.arg(include_inactive)::boolean OR deactivated_at IS NULL)
ORDER BY code
LIMIT sqlc.arg(page_size);

-- name: ListClientLogisticsSites :many
-- Each branch can seek by (owner_client_id, code) and stop after one page.
SELECT * FROM (
    (SELECT public_site.* FROM logistics_sites AS public_site
     WHERE public_site.owner_client_id IS NULL AND public_site.code > sqlc.arg(after_code)
       AND (sqlc.narg(kind)::logistics_site_kind IS NULL OR public_site.kind = sqlc.narg(kind))
       AND (sqlc.arg(include_inactive)::boolean OR public_site.deactivated_at IS NULL)
     ORDER BY public_site.code LIMIT sqlc.arg(page_size))
    UNION ALL
    (SELECT owned_site.* FROM logistics_sites AS owned_site
     WHERE owned_site.owner_client_id = sqlc.arg(client_id) AND owned_site.code > sqlc.arg(after_code)
       AND (sqlc.narg(kind)::logistics_site_kind IS NULL OR owned_site.kind = sqlc.narg(kind))
       AND (sqlc.arg(include_inactive)::boolean OR owned_site.deactivated_at IS NULL)
     ORDER BY owned_site.code LIMIT sqlc.arg(page_size))
) AS visible_sites
ORDER BY visible_sites.code
LIMIT sqlc.arg(page_size);

-- name: InsertLogisticsSite :one
INSERT INTO logistics_sites (code, unlocode, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
VALUES (sqlc.arg(code), sqlc.narg(unlocode), sqlc.arg(name), sqlc.arg(kind),
        sqlc.arg(latitude), sqlc.arg(longitude), sqlc.narg(owner_client_id), sqlc.arg(actor_id), sqlc.arg(actor_id))
ON CONFLICT DO NOTHING
RETURNING *;

-- name: LogisticsSiteCodeExists :one
SELECT EXISTS (SELECT 1 FROM logistics_sites WHERE code = $1);

-- name: LockLogisticsSite :one
SELECT * FROM logistics_sites WHERE code = $1 FOR UPDATE;

-- name: UpdateLogisticsSite :one
UPDATE logistics_sites SET name = sqlc.arg(name), kind = sqlc.arg(kind),
    latitude = sqlc.arg(latitude), longitude = sqlc.arg(longitude),
    updated_by = sqlc.arg(actor_id), updated_at = statement_timestamp(), version = version + 1
WHERE code = sqlc.arg(code) AND version = sqlc.arg(expected_version)
RETURNING *;

-- name: SetLogisticsSiteActive :one
UPDATE logistics_sites SET
    deactivated_at = CASE WHEN sqlc.arg(active)::boolean THEN NULL ELSE statement_timestamp() END,
    deactivated_by = CASE WHEN sqlc.arg(active)::boolean THEN NULL ELSE sqlc.arg(actor_id)::uuid END,
    updated_by = sqlc.arg(actor_id), updated_at = statement_timestamp(), version = version + 1
WHERE code = sqlc.arg(code) AND version = sqlc.arg(expected_version)
RETURNING *;
