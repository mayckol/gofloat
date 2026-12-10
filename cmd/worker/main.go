package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/messaging"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/service"
)

// maintenanceInterval is how often expired technical rows are deleted.
const maintenanceInterval = time.Minute

// topicRetry is the wait between attempts to create the topics while Kafka is not reachable.
const topicRetry = 2 * time.Second

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 0:
		runWorker()
	case len(args) == 2 && args[0] == "backfill-audit":
		runBackfill(args[1])
	default:
		fail("unknown command", errors.New("usage: worker [backfill-audit <outbox id>]"))
	}
}

func runWorker() {
	cfg := loadConfig()
	// The relay's lock pins one pooled connection; the other tasks need at least one more (Q44).
	if cfg.DBMaxConns < 2 {
		fail("invalid config", errors.New("DB_MAX_CONNS: must be at least 2 for the worker"))
	}
	log, err := logger.New(cfg.LogLevel)
	if err != nil {
		fail("build logger", err)
	}
	tel, err := telemetry.Setup("worker", cfg.OTLPEndpoint, log)
	if err != nil {
		fail("set up telemetry", err)
	}
	pool := buildPool(cfg, tel)
	// Neither client connects yet: the worker starts while Kafka is down, and its tasks wait for it.
	producer, err := kgo.NewClient(kgo.SeedBrokers(cfg.KafkaBrokers...))
	if err != nil {
		fail("build kafka producer", err)
	}
	consumerClient, err := kgo.NewClient(append(messaging.ConsumerOptions(), kgo.SeedBrokers(cfg.KafkaBrokers...))...)
	if err != nil {
		fail("build kafka consumer", err)
	}
	metricsListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+strconv.Itoa(cfg.MetricsPort))
	if err != nil {
		fail("listen", err)
	}

	// The signals are caught before "starting" is logged, so one sent right after that line is not lost.
	ctx, stop := signal.NotifyContext(logger.WithContext(context.Background(), log), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lc := lifecycle.New(lifecycle.DefaultDeadlines)
	// Closers run in reverse order: the Kafka clients close before the pool, the telemetry last.
	lc.AddCloser("tracer", tel.CloseTracer)
	lc.AddCloser("meter", tel.CloseMeter)
	lc.AddCloser("postgres", func(context.Context) error {
		pool.Close()
		return nil
	})
	lc.AddCloser("kafka", func(context.Context) error {
		consumerClient.Close()
		producer.Close()
		return nil
	})

	outbox := repository.NewOutboxRepository(pool)
	maintenance := service.NewMaintenance(repository.NewIdempotencyRepository(pool), outbox, cfg.OutboxRetention, time.Now)
	lc.AddTask("maintenance", func(ctx context.Context) error { return maintenance.Run(ctx, maintenanceInterval) })
	relay := messaging.NewRelay(repository.NewRelayLock(pool), outbox, producer, tel.TracerProvider(), time.Now)
	lc.AddTask("outbox relay", withTopics(producer, cfg.KafkaTopicPartitions, relay.Run))
	consumer := messaging.NewConsumer(consumerClient, repository.NewAuditRepository(pool), tel.TracerProvider(), time.Now)
	lc.AddTask("audit consumer", withTopics(producer, cfg.KafkaTopicPartitions, consumer.Run))
	if err := messaging.RegisterLagMetrics(tel.MeterProvider().Meter("github.com/mayckol/gofloat/cmd/worker"),
		outbox, kadm.NewClient(producer), time.Now); err != nil {
		fail("register metrics", err)
	}

	readiness := &webserver.Readiness{}
	readiness.Register("postgres", database.PingCheck(pool))
	readiness.Register("kafka", producer.Ping)
	server := telemetry.NewMetricsServer(metricsListener, tel.MetricsHandler())
	server.Handle("GET /livez", http.HandlerFunc(webserver.Livez))
	server.Handle("GET /readyz", http.HandlerFunc(readiness.Readyz))
	lc.AddServer(server)

	log.Info("starting", zap.String("service", "worker"))
	if err := lc.Run(ctx); err != nil {
		fail("stop", err)
	}
	log.Info("stopped", zap.String("service", "worker"))
}

// withTopics runs run once the topics exist, creating them if needed and retrying while Kafka is down.
// The broker never creates them itself (auto-create is off), so a topic is never made with one partition.
func withTopics(client *kgo.Client, partitions int32, run func(ctx context.Context) error) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		for {
			err := messaging.EnsureTopics(ctx, client, partitions)
			if err == nil {
				return run(ctx)
			}
			logger.FromContext(ctx).Warn("kafka topics not ready: retrying", zap.Error(err))
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(topicRetry):
			}
		}
	}
}

// runBackfill copies the published events the audit misses, up to the given outbox id, into the audit:
// the recovery step of docs/decisions.md for an audit offset Kafka no longer holds.
func runBackfill(through string) {
	id, err := strconv.ParseInt(through, 10, 64)
	if err != nil || id < 1 {
		fail("invalid outbox id", errors.New("the outbox id must be a whole number of at least 1"))
	}
	cfg := loadConfig()
	log, err := logger.New(cfg.LogLevel)
	if err != nil {
		fail("build logger", err)
	}
	pool := buildPool(cfg, nil)
	defer pool.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	added, err := messaging.Backfill(ctx, repository.NewOutboxRepository(pool), repository.NewAuditRepository(pool), id, time.Now)
	if err != nil {
		fail("backfill the audit", err)
	}
	log.Info("audit backfilled", zap.Int64("through_outbox_id", id), zap.Int("added", added))
}

func loadConfig() configs.Config {
	cfg, err := configs.Load(os.Getenv)
	if err != nil {
		fail("invalid config", err)
	}
	return cfg
}

// buildPool does not connect: each task tries again while Postgres is down.
func buildPool(cfg configs.Config, tel *telemetry.Telemetry) *pgxpool.Pool {
	opts := database.PoolOptions{
		URL:             cfg.DatabaseURL,
		MaxConns:        cfg.DBMaxConns,
		ConnectTimeout:  cfg.DBConnectTimeout,
		MaxConnLifetime: cfg.DBMaxConnLifetime,
		MaxConnIdleTime: cfg.DBMaxConnIdleTime,
	}
	if tel != nil {
		opts.TracerProvider = tel.TracerProvider()
	}
	pool, err := database.NewPool(opts)
	if err != nil {
		fail("build database pool", err)
	}
	return pool
}

// fail writes one JSON error line to stderr and exits with code 1.
func fail(msg string, err error) {
	logger.NewStderr().Error(msg, zap.Error(err))
	os.Exit(1)
}
