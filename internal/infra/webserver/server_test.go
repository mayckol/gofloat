package webserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// testOptions are limits no test reaches by accident; a test lowers the one it checks.
func testOptions(routes func(r chi.Router)) webserver.Options {
	return webserver.Options{
		Routes:         routes,
		RequestTimeout: 10 * time.Second,
		MaxBodyBytes:   1 << 20,
		MaxInFlight:    10,
	}
}

func okRoute(w http.ResponseWriter, _ *http.Request) {
	_ = handlers.JSON(w, http.StatusOK, map[string]string{"status": "fine"}, handlers.JSONOptions{})
}

func panicRoute(http.ResponseWriter, *http.Request) {
	panic("dsn=secret")
}

// blocker is a route that holds every request until it is opened. It opens when the test ends,
// so a handler a failed test left blocked does not outlive it.
type blocker struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlocker(t *testing.T) *blocker {
	t.Helper()
	b := &blocker{started: make(chan struct{}, 8), release: make(chan struct{})}
	t.Cleanup(b.open)
	return b
}

func (b *blocker) open() {
	b.once.Do(func() { close(b.release) })
}

func (b *blocker) route(w http.ResponseWriter, r *http.Request) {
	b.started <- struct{}{}
	<-b.release
	okRoute(w, r)
}

// waitFor waits for an event; the bound only keeps a broken test from hanging.
func waitFor(t *testing.T, event <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for "+what)
	}
}

// serve sends one request through the whole router. The request logger records every line at level or above.
func serve(srv *webserver.Server, level zapcore.Level, method, path string) (*httptest.ResponseRecorder, *observer.ObservedLogs) {
	core, logs := observer.New(level)
	req := httptest.NewRequest(method, path, nil).WithContext(logger.WithContext(context.Background(), zap.New(core)))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec, logs
}

// serveInBackground sends a GET through the router on its own goroutine.
// The returned channel closes when the router has answered.
func serveInBackground(srv *webserver.Server, path string) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}()
	return done
}

func TestUnknownPathsAndWrongMethodsGetProblemJSONWithTheRequestID(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantCode   string
	}{
		{"unknown path under api", http.MethodGet, "/api/v1/nope", http.StatusNotFound, "route.not_found"},
		{"unknown path at the root", http.MethodGet, "/nope", http.StatusNotFound, "route.not_found"},
		{"wrong method on a probe", http.MethodDelete, "/livez", http.StatusMethodNotAllowed, "route.method_not_allowed"},
		{"wrong method on an api route", http.MethodPost, "/api/v1/ok", http.StatusMethodNotAllowed, "route.method_not_allowed"},
	}
	srv := webserver.New(testOptions(func(r chi.Router) { r.Get("/ok", okRoute) }))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, _ := serve(srv, zapcore.InfoLevel, tt.method, tt.path)

			assert.Equal(t, tt.wantStatus, rec.Code)
			body := decodeProblem(t, rec)
			assert.Equal(t, tt.wantCode, body["code"])
			id := rec.Header().Get("X-Request-ID")
			require.NotEmpty(t, id)
			assert.Equal(t, id, body["request_id"])
		})
	}
}

func TestProbeAccessLinesAreWrittenAtDebugLevelOnly(t *testing.T) {
	tests := []struct {
		name      string
		level     zapcore.Level
		path      string
		wantLines int
	}{
		{"livez at info level", zapcore.InfoLevel, "/livez", 0},
		{"readyz at info level", zapcore.InfoLevel, "/readyz", 0},
		{"livez at debug level", zapcore.DebugLevel, "/livez", 1},
		{"api route at info level", zapcore.InfoLevel, "/api/v1/ok", 1},
	}
	srv := webserver.New(testOptions(func(r chi.Router) { r.Get("/ok", okRoute) }))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, logs := serve(srv, tt.level, http.MethodGet, tt.path)

			require.Equal(t, http.StatusOK, rec.Code)
			lines := logs.FilterMessage("request").All()
			require.Len(t, lines, tt.wantLines)
			for _, line := range lines {
				assert.Equal(t, tt.path, line.ContextMap()["path"])
			}
		})
	}
}

func TestAPanickingRequestFreesTheLoadShedSlot(t *testing.T) {
	opts := testOptions(func(r chi.Router) {
		r.Get("/panic", panicRoute)
		r.Get("/ok", okRoute)
	})
	opts.MaxInFlight = 1
	srv := webserver.New(opts)

	panicked, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/api/v1/panic")
	next, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/api/v1/ok")

	assert.Equal(t, http.StatusInternalServerError, panicked.Code)
	assert.Equal(t, "internal", decodeProblem(t, panicked)["code"])
	assert.Equal(t, http.StatusOK, next.Code)
}

func TestProbesAnswerWhileTheLoadShedIsFull(t *testing.T) {
	block := newBlocker(t)
	opts := testOptions(func(r chi.Router) {
		r.Get("/block", block.route)
		r.Get("/x", okRoute)
	})
	opts.MaxInFlight = 1
	srv := webserver.New(opts)
	serveInBackground(srv, "/api/v1/block")
	waitFor(t, block.started, "the request that fills the load shed")

	livez, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/livez")
	readyz, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/readyz")
	api, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/api/v1/x")

	assert.Equal(t, http.StatusOK, livez.Code)
	assert.Equal(t, http.StatusOK, readyz.Code)
	assert.Equal(t, http.StatusServiceUnavailable, api.Code)
	assert.Equal(t, "1", api.Header().Get("Retry-After"))
	assert.Equal(t, "server.overloaded", decodeProblem(t, api)["code"])
}

func TestMarkNotReadyTurnsReadyzTo503AndLeavesLivezAlone(t *testing.T) {
	srv := webserver.New(testOptions(nil))

	srv.MarkNotReady()
	readyz, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/readyz")
	livez, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/livez")

	assert.Equal(t, http.StatusServiceUnavailable, readyz.Code)
	assert.Equal(t, "server.shutting_down", decodeProblem(t, readyz)["code"])
	assert.Equal(t, http.StatusOK, livez.Code)
}

func TestReadyzRunsTheChecksOfTheRegistryTheServerWasGiven(t *testing.T) {
	readiness := &webserver.Readiness{}
	readiness.Register("postgres", failsWith(assert.AnError))
	opts := testOptions(nil)
	opts.Readiness = readiness
	srv := webserver.New(opts)

	rec, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/readyz")

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "server.not_ready", decodeProblem(t, rec)["code"])
}

func TestInFlightCountsARequestUntilItReturns(t *testing.T) {
	block := newBlocker(t)
	srv := webserver.New(testOptions(func(r chi.Router) { r.Get("/block", block.route) }))
	require.Zero(t, srv.InFlight())

	done := serveInBackground(srv, "/api/v1/block")
	waitFor(t, block.started, "the blocked request")
	assert.Equal(t, 1, srv.InFlight())

	block.open()
	waitFor(t, done, "the blocked request to return")
	assert.Zero(t, srv.InFlight())
}
