-- name: InsertCoordinate :one
INSERT INTO coordinates (lat, lon) VALUES ($1, $2) RETURNING id;

-- name: GetCoordinate :one
SELECT lat, lon FROM coordinates WHERE id = $1;
