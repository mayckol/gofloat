package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/golang-migrate/migrate/v4"
	pgxmigrate "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Migrate applies every embedded migration that the database at databaseURL (postgres://) has not
// applied yet, in the schema its search_path names, and returns the version the database is then
// at. Nothing to apply counts as success. ctx bounds the connect. Its errors never hold databaseURL
// or its password.
func Migrate(ctx context.Context, databaseURL string) (uint, error) {
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		// pgx's parse error quotes the URL, and redacts the password only on a best-effort basis.
		return 0, errors.New("migrate: the database URL is not a valid postgres:// URL")
	}
	db := stdlib.OpenDB(*config)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return 0, fmt.Errorf("migrate: connect: %w", err)
	}
	driver, err := pgxmigrate.WithInstance(db, &pgxmigrate.Config{})
	if err != nil {
		_ = db.Close()
		return 0, fmt.Errorf("migrate: open the migrations table: %w", err)
	}
	source, err := iofs.New(Migrations, ".")
	if err != nil {
		_ = driver.Close()
		return 0, fmt.Errorf("migrate: read the embedded migrations: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		_ = driver.Close()
		return 0, fmt.Errorf("migrate: %w", err)
	}
	defer func() { _, _ = m.Close() }()

	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return 0, fmt.Errorf("migrate: up: %w", err)
	}
	version, _, err := m.Version()
	if err != nil {
		return 0, fmt.Errorf("migrate: read the applied version: %w", err)
	}
	return version, nil
}
