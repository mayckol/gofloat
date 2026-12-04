package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver"
)

func main() {
	switch args := os.Args[1:]; {
	case len(args) == 0:
		runAPI()
	case len(args) == 1 && args[0] == "healthcheck":
		runHealthcheck()
	default:
		fail("unknown command", fmt.Errorf("arguments %q: the only command is healthcheck", args))
	}
}

func runAPI() {
	cfg := loadConfig()
	log, err := logger.New(cfg.LogLevel)
	if err != nil {
		fail("build logger", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+strconv.Itoa(cfg.HTTPPort))
	if err != nil {
		fail("listen", err)
	}

	// The signals are caught before "starting" is logged, so one sent right after that line is not lost.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lc := lifecycle.New(lifecycle.Deadlines{Drain: 15 * time.Second, Grace: 2 * time.Second, Closers: 2 * time.Second})
	lc.AddServer(webserver.New(webserver.Options{
		Listener:       listener,
		RequestTimeout: cfg.HTTPRequestTimeout,
		MaxBodyBytes:   cfg.HTTPMaxBodyBytes,
		MaxInFlight:    cfg.HTTPMaxInFlight,
	}))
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

// fail writes one JSON error line to stderr and exits with code 1.
func fail(msg string, err error) {
	logger.NewStderr().Error(msg, zap.Error(err))
	os.Exit(1)
}
