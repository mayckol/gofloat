// Command demo is a small web UI for the gofloat API: a map of vessels and facilities, the cargo list
// with each cargo's history, and the actions each role may take. It renders HTML with htmx fragments and
// calls the API through nginx with the demo key of the role picked in the page; the keys stay here.
package main

import (
	"context"
	"embed"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/configs"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

//go:embed templates static
var assets embed.FS

// marineURL is the free Open-Meteo Marine API; it needs no key.
const marineURL = "https://marine-api.open-meteo.com"

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 0:
		runDemo()
	case len(args) == 1 && args[0] == "healthcheck":
		cfg := loadConfig()
		if err := webserver.Healthcheck(context.Background(), "http://127.0.0.1:"+strconv.Itoa(cfg.HTTPPort)); err != nil {
			fail("healthcheck failed", err)
		}
	default:
		fail("unknown command", errors.New("usage: demo [healthcheck]"))
	}
}

func runDemo() {
	cfg := loadConfig()
	log, err := logger.New(cfg.LogLevel)
	if err != nil {
		fail("build logger", err)
	}
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", ":"+strconv.Itoa(cfg.HTTPPort))
	if err != nil {
		fail("listen", err)
	}
	app, err := newDemo(
		&apiClient{baseURL: cfg.APIURL, keys: map[entity.Role]string{
			entity.RoleViewer: cfg.ViewerKey, entity.RoleTracker: cfg.TrackerKey, entity.RoleOperator: cfg.OperatorKey,
			entity.RoleFleetAdmin: cfg.FleetAdminKey, entity.RoleAdmin: cfg.AdminKey,
		}, http: &http.Client{Timeout: 15 * time.Second}},
		newMarine(marineURL, &http.Client{Timeout: 3 * time.Second}),
	)
	if err != nil {
		fail("parse templates", err)
	}

	// The signals are caught before "starting" is logged, so one sent right after that line is not lost.
	ctx, stop := signal.NotifyContext(logger.WithContext(context.Background(), log), os.Interrupt, syscall.SIGTERM)
	defer stop()
	lc := lifecycle.New(lifecycle.DefaultDeadlines)
	lc.AddServer(newServer(listener, app.routes()))
	log.Info("starting", zap.String("service", "demo"), zap.String("addr", listener.Addr().String()))
	if err := lc.Run(ctx); err != nil {
		fail("stop", err)
	}
	log.Info("stopped", zap.String("service", "demo"))
}

func loadConfig() configs.DemoConfig {
	cfg, err := configs.LoadDemo(os.Getenv)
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

// server is the demo's http.Server as lifecycle runs and stops it.
type server struct {
	httpServer *http.Server
	listener   net.Listener
	cancelBase context.CancelFunc
	inFlight   atomic.Int64
}

var _ lifecycle.Server = (*server)(nil)

func newServer(listener net.Listener, handler http.Handler) *server {
	baseCtx, cancelBase := context.WithCancel(context.Background())
	s := &server{listener: listener, cancelBase: cancelBase}
	s.httpServer = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.inFlight.Add(1)
			defer s.inFlight.Add(-1)
			handler.ServeHTTP(w, r)
		}),
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

func (s *server) Serve() error {
	if err := s.httpServer.Serve(s.listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// MarkNotReady does nothing: the demo has only /livez.
func (s *server) MarkNotReady()                      {}
func (s *server) Shutdown(ctx context.Context) error { return s.httpServer.Shutdown(ctx) }
func (s *server) CancelBase()                        { s.cancelBase() }
func (s *server) Close() error                       { return s.httpServer.Close() }
func (s *server) InFlight() int                      { return int(s.inFlight.Load()) }

// routes are the demo's pages, fragments and actions under /demo/, behind the api's own recover,
// request id and access log middleware. Every action is a POST from htmx.
func (d *demo) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", webserver.Livez)
	mux.Handle("GET /demo/static/", http.StripPrefix("/demo/", http.FileServerFS(assets)))
	mux.HandleFunc("GET /demo/{$}", d.page)
	mux.HandleFunc("POST /demo/role", d.switchRole)

	mux.HandleFunc("GET /demo/vessels", d.vesselList)
	mux.HandleFunc("GET /demo/cargoes", d.cargoList)
	mux.HandleFunc("GET /demo/facilities", d.facilityList)
	mux.HandleFunc("GET /demo/vessels/{id}", d.vesselDetail)
	mux.HandleFunc("GET /demo/vessels/{id}/sea", d.seaConditions)
	mux.HandleFunc("GET /demo/cargoes/{id}", d.cargoDetail)
	mux.HandleFunc("GET /demo/facilities/{code}", d.facilityDetail)
	mux.HandleFunc("GET /demo/new/{kind}", d.newForm)

	mux.HandleFunc("POST /demo/cargoes", d.action(d.bookCargo))
	mux.HandleFunc("POST /demo/cargoes/{id}/edit", d.action(d.editCargo))
	mux.HandleFunc("POST /demo/cargoes/{id}/cancel", d.action(d.cancelCargo))
	mux.HandleFunc("POST /demo/cargoes/{id}/status", d.action(d.changeStatus))
	mux.HandleFunc("POST /demo/cargoes/{id}/tracking", d.action(d.reportTracking))
	mux.HandleFunc("POST /demo/vessels", d.action(d.registerVessel))
	mux.HandleFunc("POST /demo/vessels/{id}/edit", d.action(d.editVessel))
	mux.HandleFunc("POST /demo/vessels/{id}/location", d.action(d.moveVessel))
	mux.HandleFunc("POST /demo/vessels/{id}/delete", d.action(d.deleteVessel))
	mux.HandleFunc("POST /demo/facilities", d.action(d.addFacility))
	mux.HandleFunc("POST /demo/facilities/{code}/{change}", d.action(d.changeFacility))
	return middleware.Recover(middleware.RequestID(middleware.AccessLog(mux)))
}
