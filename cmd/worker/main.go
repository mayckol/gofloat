package main

import (
	"context"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
)

func main() {
	cfg, err := configs.Load(os.Getenv)
	if err != nil {
		fail("invalid config", err)
	}
	log, err := logger.New(cfg.LogLevel)
	if err != nil {
		fail("build logger", err)
	}
	tel, err := telemetry.Setup("worker", cfg.OTLPEndpoint, log)
	if err != nil {
		fail("set up telemetry", err)
	}
	metricsListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+strconv.Itoa(cfg.MetricsPort))
	if err != nil {
		fail("listen", err)
	}

	// The signals are caught before "starting" is logged, so one sent right after that line is not lost.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The worker has no work yet: it serves its metrics, waits for the signal and stops.
	lc := lifecycle.New(lifecycle.DefaultDeadlines)
	// Registered first, so they run last, after every closer added later.
	lc.AddCloser("tracer", tel.CloseTracer)
	lc.AddCloser("meter", tel.CloseMeter)
	lc.AddServer(telemetry.NewMetricsServer(metricsListener, tel.MetricsHandler()))
	log.Info("starting", zap.String("service", "worker"))
	if err := lc.Run(ctx); err != nil {
		fail("stop", err)
	}
	log.Info("stopped", zap.String("service", "worker"))
}

// fail writes one JSON error line to stderr and exits with code 1.
func fail(msg string, err error) {
	logger.NewStderr().Error(msg, zap.Error(err))
	os.Exit(1)
}
