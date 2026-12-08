// Package webserver is the HTTP server of the api: the chi router with its middleware, the health
// probes, and the lifecycle of the http.Server behind it.
package webserver

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/service"
)

// Server is what lifecycle runs and stops.
var _ lifecycle.Server = (*Server)(nil)

// Options configures a Server.
type Options struct {
	// Listener is where the server accepts connections.
	Listener net.Listener
	// Readiness holds the checks behind /readyz. Nil gives an empty registry.
	Readiness *Readiness
	// Routes mounts the handlers under /api/v1, after the timeout, body limit, load shed and
	// authentication. Nil mounts none.
	Routes func(r chi.Router)
	// Authenticator tells who calls /api/v1. Nil refuses every /api/v1 request with 401.
	Authenticator middleware.Authenticator

	// RequestTimeout is the deadline of every /api/v1 request. Zero means 10 s.
	RequestTimeout time.Duration
	// MaxBodyBytes caps every /api/v1 request body. Zero means 1 MiB.
	MaxBodyBytes int64
	// MaxInFlight is how many /api/v1 requests may run at once. Zero means 20, the default pool size.
	MaxInFlight int

	// ReadHeaderTimeout is how long a client has to send its headers. Zero means 5 s.
	ReadHeaderTimeout time.Duration
	// IdleTimeout is how long a keep-alive connection may wait for its next request. Zero means 120 s.
	IdleTimeout time.Duration

	// MeterProvider holds the http.rejected counter of load-shed and timeout answers and the request
	// metrics of /api/v1. Nil counts nowhere.
	MeterProvider metric.MeterProvider
	// TracerProvider records the server span of every /api/v1 request. Nil records none.
	TracerProvider trace.TracerProvider
}

// Server is the api's HTTP server. It sets no ReadTimeout and no WriteTimeout: the request timeout
// covers a body that arrives slowly, and a write timeout would cut a slow client's valid response.
type Server struct {
	httpServer *http.Server
	listener   net.Listener
	readiness  *Readiness
	cancelBase context.CancelCauseFunc
	inFlight   atomic.Int64
}

// New builds a Server. It does not accept connections until Serve is called.
func New(opts Options) *Server {
	baseCtx, cancelBase := context.WithCancelCause(context.Background())
	s := &Server{
		listener:   opts.Listener,
		readiness:  cmp.Or(opts.Readiness, &Readiness{}),
		cancelBase: cancelBase,
	}
	s.httpServer = &http.Server{
		Handler:           s.countInFlight(newRouter(opts, s.readiness)),
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadHeaderTimeout: cmp.Or(opts.ReadHeaderTimeout, 5*time.Second),
		IdleTimeout:       cmp.Or(opts.IdleTimeout, 120*time.Second),
	}
	return s
}

// newRouter puts recover, request id, tracing, the recover inside the span and the access log on
// everything; tracing lets every path but /api/v1 through untraced. The probes stop there, so a
// saturated instance still answers them; /api/v1 adds the timeout, the body limit, the load shed and,
// last, authentication, which also guards its 404 and 405.
func newRouter(opts Options, readiness *Readiness) http.Handler {
	r := chi.NewRouter()
	r.Use(
		middleware.Recover,
		middleware.RequestID,
		middleware.Tracing(tracerProvider(opts), meterProvider(opts)),
		middleware.RecoverInSpan,
		middleware.AccessLog,
	)
	r.NotFound(handlers.NotFound)
	r.MethodNotAllowed(handlers.MethodNotAllowed)

	r.Get("/livez", Livez)
	r.Get("/readyz", readiness.Readyz)
	rejected := handlers.NewRejectedCounter(meterProvider(opts))
	r.Route("/api/v1", func(r chi.Router) {
		api := chi.Chain(
			carryRejected(rejected),
			middleware.Timeout(cmp.Or(opts.RequestTimeout, 10*time.Second)),
			middleware.BodyLimit(cmp.Or(opts.MaxBodyBytes, 1<<20)),
			middleware.LoadShed(cmp.Or(opts.MaxInFlight, 20)),
			middleware.Authenticate(opts.Authenticator),
		)
		r.Use(api...)
		r.NotFound(afterAuthentication(api, handlers.NotFound))
		r.MethodNotAllowed(afterAuthentication(api, handlers.MethodNotAllowed))
		if opts.Routes != nil {
			opts.Routes(r)
		}
	})
	return r
}

// LogisticsSitesRoutes registers the catalog operations under the production API prefix.
func LogisticsSitesRoutes(sites *service.LogisticsSites) func(chi.Router) {
	h := handlers.LogisticsSites{Service: sites}
	return func(r chi.Router) {
		read := r.With(middleware.Require(entity.PermLogisticsSitesRead))
		read.Get("/logistics-sites", handlers.Handle(h.List))
		read.Get("/logistics-sites/{code}", handlers.Handle(h.Get))

		write := r.With(middleware.Require(entity.PermLogisticsSitesWrite))
		write.Post("/logistics-sites", handlers.Handle(h.Create))
		write.Patch("/logistics-sites/{code}", handlers.Handle(h.Patch))
		write.Post("/logistics-sites/{code}/deactivate", handlers.Handle(h.Deactivate))
		write.Post("/logistics-sites/{code}/reactivate", handlers.Handle(h.Reactivate))
	}
}

func meterProvider(opts Options) metric.MeterProvider {
	if opts.MeterProvider == nil {
		return noop.NewMeterProvider()
	}
	return opts.MeterProvider
}

func tracerProvider(opts Options) trace.TracerProvider {
	if opts.TracerProvider == nil {
		return tracenoop.NewTracerProvider()
	}
	return opts.TracerProvider
}

// carryRejected puts the http.rejected counter on the request context, where LoadShed and
// handlers.Handle count their rejections.
func carryRejected(counter metric.Int64Counter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(handlers.WithRejected(r.Context(), counter)))
		})
	}
}

// afterAuthentication answers a /api/v1 404 or 405 only to an authenticated caller. A group with no
// routes skips its middleware and calls its NotFound directly, so a request that has not been
// through api yet goes through it now; one that has is answered as is, so it is not authenticated
// twice nor holds a second load-shed slot.
func afterAuthentication(api chi.Middlewares, answer http.HandlerFunc) http.HandlerFunc {
	throughAPI := api.HandlerFunc(answer)
	return func(w http.ResponseWriter, r *http.Request) {
		if _, isAuthenticated := entity.PrincipalFrom(r.Context()); isAuthenticated {
			answer(w, r)
			return
		}
		throughAPI.ServeHTTP(w, r)
	}
}

// countInFlight counts the requests that have started and not yet returned. It is the outermost
// wrapper, so the count also holds a handler that outlives its connection after a forced Close.
func (s *Server) countInFlight(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		next.ServeHTTP(w, r)
	})
}

// Handler is the whole router, for tests that send requests without a socket.
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Serve accepts connections on the listener until the server is shut down or closed, and then
// returns nil. Any other error, such as a failing listener, is returned.
func (s *Server) Serve() error {
	if err := s.httpServer.Serve(s.listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// MarkNotReady makes /readyz answer 503 server.shutting_down. /livez is not affected.
func (s *Server) MarkNotReady() {
	s.readiness.MarkNotReady()
}

// Shutdown refuses new connections and waits for in-flight requests until ctx ends.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

// CancelBase cancels the context every request inherits, with the cause handlers.Handle answers
// as 503 server.shutting_down.
func (s *Server) CancelBase() {
	s.cancelBase(handlers.ErrShuttingDown)
}

// Close drops every connection. A handler that is still running keeps its goroutine.
func (s *Server) Close() error {
	return s.httpServer.Close()
}

// InFlight is the number of requests that have started and not yet returned.
func (s *Server) InFlight() int {
	return int(s.inFlight.Load())
}
