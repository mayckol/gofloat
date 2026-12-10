package main

import (
	"context"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/infra/webserver/routes"
	"github.com/mayckol/gofloat/internal/service"
)

// commands run the binary's subcommands, by their first word, on every argument.
var commands = map[string]func(args []string){
	"healthcheck": withoutArguments(runHealthcheck),
	"migrate":     withoutArguments(runMigrate),
	"client":      runAccess,
	"key":         runAccess,
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		runAPI()
		return
	}
	run, known := commands[args[0]]
	if !known {
		failUnknownCommand(args)
	}
	run(args)
}

// withoutArguments runs run when the command word is the only argument.
func withoutArguments(run func()) func(args []string) {
	return func(args []string) {
		if len(args) != 1 {
			failUnknownCommand(args)
		}
		run()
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
	keys := database.NewKeySnapshot(repository.NewAPIAccessRepository(pool), database.KeySnapshotOptions{
		Interval:      cfg.AuthRefreshInterval,
		MaxAge:        cfg.AuthMaxSnapshotAge,
		MeterProvider: tel.MeterProvider(),
		Logger:        log,
	})
	lc.AddTask("auth keys", keys.Run)
	// Registered after postgres, so the last uses are written before the pool closes.
	lc.AddCloser("last used", keys.FlushLastUsed)
	readiness := &webserver.Readiness{}
	readiness.Register("postgres", database.PingCheck(pool))
	readiness.Register("auth_keys", keys.ReadyCheck)
	txManager := database.NewTxManager(pool)
	facilityService := service.NewFacilities(repository.NewFacilityRepository(pool), txManager, time.Now)
	facilities := handlers.NewFacilities(facilityService)
	vesselStore := repository.NewVesselRepository(pool)
	vessels := handlers.NewVessels(service.NewVessels(vesselStore, facilityService, txManager, time.Now))
	cargoStore := repository.NewCargoRepository(pool)
	trackingStore := repository.NewTrackingRepository(pool)
	keyStore := repository.NewIdempotencyRepository(pool)
	cargoes := handlers.NewCargoes(service.NewCargoes(cargoStore, vesselStore, trackingStore,
		repository.NewOutboxRepository(pool), keyStore, facilityService, txManager, time.Now))
	tracking := handlers.NewTracking(service.NewTracking(cargoStore, trackingStore, facilityService, keyStore, txManager, time.Now))
	lc.AddServer(webserver.New(webserver.Options{
		Listener:  listener,
		Readiness: readiness,
		Routes: routes.Mount(routes.Handlers{
			Facilities: facilities, Vessels: vessels, Cargoes: cargoes, Tracking: tracking,
		}),
		Authenticator:  middleware.NewAPIKeyAuthenticator(keys, time.Now),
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
	if err := webserver.Healthcheck(context.Background(), "http://127.0.0.1:"+strconv.Itoa(cfg.HTTPPort)); err != nil {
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
