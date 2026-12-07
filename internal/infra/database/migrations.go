// Package database holds the Postgres schema migrations and the code that talks to Postgres.
package database

import (
	"embed"
	"io/fs"
)

// migrationFiles holds the golang-migrate files, NNNNNN_name.up.sql and NNNNNN_name.down.sql.
//
// A migration never names a schema (no "public." prefix, no SET search_path) and never creates an
// extension. Integration tests apply every migration inside their own schema of one shared database:
// a schema prefix makes their objects collide, and an extension belongs to the whole database, so
// either one fails the per-test schemas with "already exists".
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrations holds the migration files built into the binary, at the root of the FS.
// fs.Sub fails only on an invalid path, and "migrations" is a valid one.
var Migrations, _ = fs.Sub(migrationFiles, "migrations")
