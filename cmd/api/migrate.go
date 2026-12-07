package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/golang-migrate/migrate/v4/source/iofs"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/database"
)

// runMigrate applies the migrations built into the binary that the database has not applied yet.
// Nothing to apply is a success, so compose can run it on every start.
func runMigrate() {
	cfg := loadConfig()
	log := buildLogger(cfg.LogLevel)
	ctx, cancel := context.WithTimeout(context.Background(), cfg.DBConnectTimeout)
	defer cancel()
	if err := database.Migrate(ctx, cfg.DatabaseURL); err != nil {
		fail("migrate", err)
	}
	version, err := latestVersion(database.Migrations)
	if err != nil {
		fail("migrate", err)
	}
	log.Info("migrated", zap.Uint("version", version))
}

// latestVersion is the highest version among the migrations in fsys: the version of a database that
// Migrate has just brought up to date.
func latestVersion(fsys fs.FS) (uint, error) {
	source, err := iofs.New(fsys, ".")
	if err != nil {
		return 0, fmt.Errorf("read the embedded migrations: %w", err)
	}
	defer func() { _ = source.Close() }()
	version, err := source.First()
	for err == nil {
		var next uint
		next, err = source.Next(version)
		if err == nil {
			version = next
		}
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("read the embedded migrations: %w", err)
	}
	return version, nil
}
