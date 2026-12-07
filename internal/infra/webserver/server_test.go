package webserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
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
	req := httptest.NewRequestWithContext(logger.WithContext(context.Background(), zap.New(core)), method, path, nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec, logs
}

// serveInBackground sends a GET through the router on its own goroutine.
func serveInBackground(srv *webserver.Server, path string) {
	go srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
}

// echoBody is the request type of the route that reads a body.
type echoBody struct {
	Name string `json:"name" zog:"name"`
}

func (echoBody) Schema() *z.StructSchema {
	return z.Struct(z.Shape{"Name": z.String().Required()})
}

func echoRoute(w http.ResponseWriter, r *http.Request) error {
	var body echoBody
	if err := handlers.Decode(r, &body); err != nil {
		return err
	}
	return handlers.JSON(w, http.StatusOK, body, handlers.JSONOptions{})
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

func TestProbesAnswerThroughTheRouter(t *testing.T) {
	tests := []struct {
		name             string
		check            webserver.ReadinessCheck // nil leaves the registry empty
		isMarkedNotReady bool
		path             string
		wantStatus       int
		wantBody         string // the JSON body of a 200
		wantCode         string // the problem code of a 503
	}{
		{name: "livez is ok", path: "/livez", wantStatus: 200, wantBody: `{"status":"ok"}`},
		{name: "readyz with an empty registry is ready", path: "/readyz", wantStatus: 200, wantBody: `{"status":"ready"}`},
		{name: "readyz with a failing check is not ready", check: failsWith(assert.AnError), path: "/readyz",
			wantStatus: 503, wantCode: "server.not_ready"},
		{name: "readyz after MarkNotReady is shutting down though the checks pass", check: passes, isMarkedNotReady: true, path: "/readyz",
			wantStatus: 503, wantCode: "server.shutting_down"},
		{name: "livez after MarkNotReady stays ok", check: passes, isMarkedNotReady: true, path: "/livez",
			wantStatus: 200, wantBody: `{"status":"ok"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			readiness := &webserver.Readiness{}
			if tt.check != nil {
				readiness.Register("postgres", tt.check)
			}
			opts := testOptions(nil)
			opts.Readiness = readiness
			srv := webserver.New(opts)
			if tt.isMarkedNotReady {
				srv.MarkNotReady()
			}

			rec, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, tt.path)

			assert.Equal(t, tt.wantStatus, rec.Code)
			if tt.wantCode != "" {
				assert.Equal(t, "1", rec.Header().Get("Retry-After"))
				assert.Equal(t, tt.wantCode, decodeProblem(t, rec)["code"])
				return
			}
			assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
		})
	}
}

// rejectedCounts returns the http.rejected count of every reason the reader has seen.
func rejectedCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	counts := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != "http.rejected" || !ok {
				continue
			}
			for _, p := range sum.DataPoints {
				reason, _ := p.Attributes.Value("reason")
				counts[reason.AsString()] = p.Value
			}
		}
	}
	return counts
}

func TestNewExportsBothRejectionSeriesAtZeroAndCountsTheRejectionsOfTheAPIRoutes(t *testing.T) {
	tests := []struct {
		name string
		send func(t *testing.T, srv *webserver.Server, block *blocker)
		want map[string]int64
	}{
		{
			name: "right after New",
			send: func(*testing.T, *webserver.Server, *blocker) {},
			want: map[string]int64{"server.overloaded": 0, "request.timeout": 0},
		},
		{
			name: "after a load-shed 503",
			send: func(t *testing.T, srv *webserver.Server, block *blocker) {
				serveInBackground(srv, "/api/v1/block")
				waitFor(t, block.started, "the request that fills the load shed")
				rec, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/api/v1/wait")
				require.Equal(t, "server.overloaded", decodeProblem(t, rec)["code"])
			},
			want: map[string]int64{"server.overloaded": 1, "request.timeout": 0},
		},
		{
			name: "after a timeout 503",
			send: func(t *testing.T, srv *webserver.Server, _ *blocker) {
				rec, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/api/v1/wait")
				require.Equal(t, "request.timeout", decodeProblem(t, rec)["code"])
			},
			want: map[string]int64{"server.overloaded": 0, "request.timeout": 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := newBlocker(t)
			reader := sdkmetric.NewManualReader()
			opts := testOptions(func(r chi.Router) {
				r.Get("/block", block.route)
				r.Get("/wait", handlers.Handle(func(_ http.ResponseWriter, r *http.Request) error {
					<-r.Context().Done()
					return r.Context().Err()
				}))
			})
			opts.MaxInFlight = 1
			opts.RequestTimeout = 10 * time.Millisecond
			opts.MeterProvider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			srv := webserver.New(opts)

			tt.send(t, srv, block)

			assert.Equal(t, tt.want, rejectedCounts(t, reader))
		})
	}
}

// A zero limit would turn every request into a 503 or a 413, so zero options take the config defaults.
func TestZeroLimitOptionsServeAnAPIRequestWithABody(t *testing.T) {
	echoWithinDeadline := func(w http.ResponseWriter, r *http.Request) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		return echoRoute(w, r)
	}
	srv := webserver.New(webserver.Options{Routes: func(r chi.Router) { r.Post("/echo", handlers.Handle(echoWithinDeadline)) }})
	rec := httptest.NewRecorder()

	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/echo", strings.NewReader(`{"name":"ship"}`)))

	assert.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body)
	assert.JSONEq(t, `{"name":"ship"}`, rec.Body.String())
}

func TestAnAPIBodyOfTheLimitIsReadAndOneByteMoreGets413(t *testing.T) {
	const limit = 64
	opts := testOptions(func(r chi.Router) { r.Post("/echo", handlers.Handle(echoRoute)) })
	opts.MaxBodyBytes = limit
	srv := webserver.New(opts)
	tests := []struct {
		name       string
		size       int
		wantStatus int
	}{
		{"exactly the limit", limit, http.StatusOK},
		{"one byte over the limit", limit + 1, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// {"name":"…"} has 11 bytes around the name.
			body := `{"name":"` + strings.Repeat("a", tt.size-11) + `"}`
			require.Len(t, body, tt.size)
			rec := httptest.NewRecorder()

			srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/echo", strings.NewReader(body)))

			assert.Equal(t, tt.wantStatus, rec.Code)
			if tt.wantStatus == http.StatusOK {
				assert.JSONEq(t, body, rec.Body.String())
				return
			}
			assert.Equal(t, "request.too_large", decodeProblem(t, rec)["code"])
		})
	}
}
