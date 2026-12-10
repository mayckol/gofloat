package telemetry

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/mayckol/gofloat/internal/infra/lifecycle"
)

// MetricsServer is what lifecycle runs and stops.
var _ lifecycle.Server = (*MetricsServer)(nil)

// MetricsServer serves only /metrics, on a listener of its own, apart from the public router.
type MetricsServer struct {
	mux        *http.ServeMux
	httpServer *http.Server
	listener   net.Listener
	cancelBase context.CancelFunc
	inFlight   atomic.Int64
}

// NewMetricsServer builds a server for metrics, such as Telemetry.MetricsHandler. It does not accept
// connections until Serve is called.
func NewMetricsServer(listener net.Listener, metrics http.Handler) *MetricsServer {
	baseCtx, cancelBase := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	s := &MetricsServer{mux: mux, listener: listener, cancelBase: cancelBase}
	mux.Handle("GET /metrics", metrics)
	s.httpServer = &http.Server{
		Handler:           s.countInFlight(mux),
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadHeaderTimeout: 5 * time.Second,
	}
	return s
}

// Handle serves pattern on the same listener, such as the worker's /livez and /readyz. Call it before Serve.
func (s *MetricsServer) Handle(pattern string, handler http.Handler) {
	s.mux.Handle(pattern, handler)
}

func (s *MetricsServer) countInFlight(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		next.ServeHTTP(w, r)
	})
}

// Serve accepts connections until the server is shut down or closed, and then returns nil. Any
// other error, such as a failing listener, is returned.
func (s *MetricsServer) Serve() error {
	if err := s.httpServer.Serve(s.listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// MarkNotReady does nothing: the metrics server has no readiness probe.
func (s *MetricsServer) MarkNotReady() {}

// Shutdown refuses new connections and waits for in-flight scrapes until ctx ends.
func (s *MetricsServer) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

// CancelBase cancels the context every scrape inherits.
func (s *MetricsServer) CancelBase() {
	s.cancelBase()
}

// Close drops every connection.
func (s *MetricsServer) Close() error {
	return s.httpServer.Close()
}

// InFlight is the number of scrapes that have started and not yet returned.
func (s *MetricsServer) InFlight() int {
	return int(s.inFlight.Load())
}
