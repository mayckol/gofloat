package main

import (
	"context"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/service"
)

// maintenanceInterval is how often expired technical rows are deleted. Space only: an expired row
// already counts as absent.
const maintenanceInterval = time.Minute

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
	// Does not connect: the worker starts while Postgres is down, and each round tries again.
	pool, err := database.NewPool(database.PoolOptions{
		URL:             cfg.DatabaseURL,
		MaxConns:        cfg.DBMaxConns,
		ConnectTimeout:  cfg.DBConnectTimeout,
		MaxConnLifetime: cfg.DBMaxConnLifetime,
		MaxConnIdleTime: cfg.DBMaxConnIdleTime,
		TracerProvider:  tel.TracerProvider(),
	})
	if err != nil {
		fail("build database pool", err)
	}
	metricsListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+strconv.Itoa(cfg.MetricsPort))
	if err != nil {
		fail("listen", err)
	}

	// The signals are caught before "starting" is logged, so one sent right after that line is not lost.
	ctx, stop := signal.NotifyContext(logger.WithContext(context.Background(), log), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lc := lifecycle.New(lifecycle.DefaultDeadlines)
	// Registered first, so they run last, after every closer added later.
	lc.AddCloser("tracer", tel.CloseTracer)
	lc.AddCloser("meter", tel.CloseMeter)
	lc.AddCloser("postgres", func(context.Context) error {
		pool.Close()
		return nil
	})
	maintenance := service.NewMaintenance(repository.NewIdempotencyRepository(pool), time.Now)
	lc.AddTask("maintenance", func(ctx context.Context) error { return maintenance.Run(ctx, maintenanceInterval) })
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
