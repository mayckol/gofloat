package main

import (
	"os"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/config"
	"github.com/mayckol/gofloat/internal/platform/logger"
)

func main() {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		fail("invalid config", err)
	}
	log, err := logger.New(cfg.LogLevel)
	if err != nil {
		fail("build logger", err)
	}
	log.Info("starting", zap.String("service", "worker"))
}

// fail writes one JSON error line to stderr and exits with code 1.
func fail(msg string, err error) {
	logger.NewStderr().Error(msg, zap.Error(err))
	os.Exit(1)
}
