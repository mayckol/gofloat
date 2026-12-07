package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/infra/webserver"
)

func main() {
	switch args := os.Args[1:]; {
	case len(args) == 0:
		runAPI()
	case len(args) == 1 && args[0] == "healthcheck":
		runHealthcheck()
	case len(args) == 1 && args[0] == "migrate":
		runMigrate()
	default:
		fail("unknown command", fmt.Errorf("arguments %q: the commands are healthcheck and migrate", args))
	}
}

func runAPI() {
	cfg := loadConfig()
	log := buildLogger(cfg.LogLevel)
	tel := setupTelemetry(cfg.OTLPEndpoint, log)
	pool := buildPool(cfg, tel)
	listener := listen(cfg.HTTPPort)
	metricsListener := listen(cfg.MetricsPort)

	// The signals are caught before "starting" is logged, so one sent right after that line is not lost.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	deadlines := lifecycle.DefaultDeadlines
	deadlines.DrainDelay = cfg.ShutdownDrainDelay
	lc := lifecycle.New(deadlines)
	// Registered first, so they run last: the spans of the final requests and queries are flushed.
	lc.AddCloser("tracer", tel.CloseTracer)
	lc.AddCloser("meter", tel.CloseMeter)
	// Closers run after the server has drained, so no request is left without its connection.
	lc.AddCloser("postgres", func(context.Context) error {
		pool.Close()
		return nil
	})
	readiness := &webserver.Readiness{}
	readiness.Register("postgres", database.PingCheck(pool))
	lc.AddServer(webserver.New(webserver.Options{
		Listener:       listener,
		Readiness:      readiness,
		RequestTimeout: cfg.HTTPRequestTimeout,
		MaxBodyBytes:   cfg.HTTPMaxBodyBytes,
		MaxInFlight:    cfg.HTTPMaxInFlight,
		MeterProvider:  tel.MeterProvider(),
		TracerProvider: tel.TracerProvider(),
	}))
	lc.AddServer(telemetry.NewMetricsServer(metricsListener, tel.MetricsHandler()))
	log.Info("starting", zap.String("service", "api"), zap.String("addr", listener.Addr().String()))
	if err := lc.Run(ctx); err != nil {
		fail("stop", err)
	}
	log.Info("stopped", zap.String("service", "api"))
}

func runHealthcheck() {
	cfg := loadConfig()
	if err := healthcheck(context.Background(), "http://127.0.0.1:"+strconv.Itoa(cfg.HTTPPort)); err != nil {
		fail("healthcheck failed", err)
	}
}

func loadConfig() configs.Config {
	cfg, err := configs.Load(os.Getenv)
	if err != nil {
		fail("invalid config", err)
	}
	return cfg
}

func buildLogger(level string) *zap.Logger {
	log, err := logger.New(level)
	if err != nil {
		fail("build logger", err)
	}
	return log
}

func setupTelemetry(endpoint string, log *zap.Logger) *telemetry.Telemetry {
	tel, err := telemetry.Setup("api", endpoint, log)
	if err != nil {
		fail("set up telemetry", err)
	}
	return tel
}

// buildPool does not connect: the api starts while Postgres is down, and /readyz reports it.
func buildPool(cfg configs.Config, tel *telemetry.Telemetry) *pgxpool.Pool {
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
	return pool
}

func listen(port int) net.Listener {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+strconv.Itoa(port))
	if err != nil {
		fail("listen", err)
	}
	return listener
}

// fail writes one JSON error line to stderr and exits with code 1.
func fail(msg string, err error) {
	logger.NewStderr().Error(msg, zap.Error(err))
	os.Exit(1)
}
