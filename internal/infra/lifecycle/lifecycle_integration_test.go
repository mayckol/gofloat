//go:build integration

package lifecycle_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
)

// hangGuard only keeps a broken run from hanging. It is not the stop-time requirement, which is the
// 100 ms drain and grace the tests pass, and it costs nothing when the run passes, so it is long
// enough for a slow -race runner.
const hangGuard = 5 * time.Second

// gate is the handler of a request the test wants to hold. It opens when the test ends,
// so a handler that ignores its context does not outlive the test.
type gate struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGate(t *testing.T) *gate {
	t.Helper()
	g := &gate{started: make(chan struct{}, 8), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *gate) open() {
	g.once.Do(func() { close(g.release) })
}

func (g *gate) finish(w http.ResponseWriter) error {
	return handlers.JSON(w, http.StatusOK, map[string]string{"status": "done"}, handlers.JSONOptions{})
}

// ignoresItsContext waits for the gate to open and nothing else.
func (g *gate) ignoresItsContext(w http.ResponseWriter, _ *http.Request) error {
	g.started <- struct{}{}
	<-g.release
	return g.finish(w)
}

// honoursItsContext gives up as soon as its request context ends.
func (g *gate) honoursItsContext(w http.ResponseWriter, r *http.Request) error {
	g.started <- struct{}{}
	select {
	case <-g.release:
		return g.finish(w)
	case <-r.Context().Done():
		return r.Context().Err()
	}
}

// api is a real server on a free loopback port. listenerClosed closes when Serve returns,
// which happens once Shutdown has closed the listener: from then on connections are refused.
type api struct {
	*webserver.Server
	addr           string
	listenerClosed chan struct{}
}

func newAPI(t *testing.T, routes func(r chi.Router)) *api {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	return &api{
		Server: webserver.New(webserver.Options{
			Listener:       listener,
			Routes:         routes,
			Authenticator:  webservertest.AdminAuthenticator{},
			RequestTimeout: 10 * time.Second,
			MaxBodyBytes:   1 << 20,
			MaxInFlight:    10,
		}),
		addr:           listener.Addr().String(),
		listenerClosed: make(chan struct{}),
	}
}

func (a *api) Serve() error {
	defer close(a.listenerClosed)
	return a.Server.Serve()
}

func (a *api) url(path string) string {
	return "http://" + a.addr + path
}

// startRun runs lc in the background. Cancelling the returned function is the stop signal.
// The logs hold what the lifecycle writes.
func startRun(t *testing.T, lc *lifecycle.Lifecycle) (stop context.CancelFunc, result <-chan error, logs *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.InfoLevel)
	ctx, stop := context.WithCancel(logger.WithContext(t.Context(), zap.New(core)))
	t.Cleanup(stop)
	done := make(chan error, 1)
	go func() { done <- lc.Run(ctx) }()
	return stop, done, logs
}

// reply is what a client got: a response, or the error of a connection that failed.
type reply struct {
	status int
	header http.Header
	body   []byte
	err    error
}

func getInBackground(t *testing.T, url string) <-chan reply {
	t.Helper()
	ch := make(chan reply, 1)
	go func() { ch <- get(t.Context(), url) }()
	return ch
}

func get(ctx context.Context, url string) reply {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return reply{err: err}
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		return reply{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: body, err: err}
}

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(hangGuard):
		require.FailNow(t, "timed out waiting for "+what)
		var zero T
		return zero
	}
}

func TestASignalRefusesNewConnectionsAndLetsAnInFlightRequestFinish(t *testing.T) {
	g := newGate(t)
	a := newAPI(t, func(r chi.Router) { r.Get("/slow", handlers.Handle(g.ignoresItsContext)) })
	lc := lifecycle.New(lifecycle.Deadlines{Drain: 10 * time.Second, Grace: 100 * time.Millisecond, Closers: time.Second})
	lc.AddServer(a)
	stop, result, _ := startRun(t, lc)
	response := getInBackground(t, a.url("/api/v1/slow"))
	await(t, g.started, "the handler to start")

	stop()
	await(t, a.listenerClosed, "the server to stop listening")
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", a.addr)
	if err == nil {
		_ = conn.Close()
	}
	require.Error(t, err, "a connection made after the stop signal must be refused")

	g.open()
	got := await(t, response, "the in-flight response")
	require.NoError(t, got.err)
	assert.Equal(t, http.StatusOK, got.status)
	assert.JSONEq(t, `{"status":"done"}`, string(got.body))
	assert.NoError(t, await(t, result, "the run to return"))
}

func TestARequestThatHonoursItsContextGets503ShuttingDownWhenTheDrainRunsOut(t *testing.T) {
	g := newGate(t)
	a := newAPI(t, func(r chi.Router) { r.Get("/slow", handlers.Handle(g.honoursItsContext)) })
	lc := lifecycle.New(lifecycle.Deadlines{Drain: 100 * time.Millisecond, Grace: 100 * time.Millisecond, Closers: time.Second})
	lc.AddServer(a)
	stop, result, _ := startRun(t, lc)
	response := getInBackground(t, a.url("/api/v1/slow"))
	await(t, g.started, "the handler to start")

	stop()

	got := await(t, response, "the response")
	require.NoError(t, got.err)
	assert.Equal(t, http.StatusServiceUnavailable, got.status)
	assert.Equal(t, "1", got.header.Get("Retry-After"))
	assert.Contains(t, string(got.body), `"code":"server.shutting_down"`)
	assert.NoError(t, await(t, result, "the run to return"))
}

func TestARequestThatIgnoresItsContextIsCutAndCountedAndTheClosersStillRun(t *testing.T) {
	g := newGate(t)
	a := newAPI(t, func(r chi.Router) { r.Get("/stuck", handlers.Handle(g.ignoresItsContext)) })
	lc := lifecycle.New(lifecycle.Deadlines{Drain: 100 * time.Millisecond, Grace: 100 * time.Millisecond, Closers: time.Second})
	lc.AddServer(a)
	var hasClosed atomic.Bool
	lc.AddCloser("recorder", func(context.Context) error {
		hasClosed.Store(true)
		return nil
	})
	stop, result, logs := startRun(t, lc)
	response := getInBackground(t, a.url("/api/v1/stuck"))
	await(t, g.started, "the handler to start")

	stop()

	assert.NoError(t, await(t, result, "the run to return"), "a stop caused by a signal is not an error")
	assert.True(t, hasClosed.Load(), "the closer must have run before the run returned")
	got := await(t, response, "the client to see its connection close")
	require.Error(t, got.err)
	assert.NotErrorIs(t, got.err, context.DeadlineExceeded, "the connection must be cut, not left to time out")
	assert.Zero(t, got.status, "a cut request gets no HTTP status")
	warnings := logs.FilterMessage("abandoned requests").All()
	require.Len(t, warnings, 1)
	assert.Equal(t, zapcore.WarnLevel, warnings[0].Level)
	assert.EqualValues(t, 1, warnings[0].ContextMap()["count"])
}
