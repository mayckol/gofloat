package main

import (
	"context"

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
	version, err := database.Migrate(ctx, cfg.DatabaseURL)
	if err != nil {
		fail("migrate", err)
	}
	log.Info("migrated", zap.Uint("version", version))
}
