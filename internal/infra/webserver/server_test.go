package webserver_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
)

// testOptions are limits no test reaches by accident; a test lowers the one it checks. Every
// request is authenticated as the admin, so only the auth tests send keys.
func testOptions(routes func(r chi.Router)) webserver.Options {
	return webserver.Options{
		Routes:         routes,
		Authenticator:  webservertest.AdminAuthenticator{},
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
	return serveRequest(srv, level, httptest.NewRequestWithContext(context.Background(), method, path, nil))
}

// serveRequest is serve for a request the test built itself, for example with its own headers.
func serveRequest(srv *webserver.Server, level zapcore.Level, req *http.Request) (*httptest.ResponseRecorder, *observer.ObservedLogs) {
	core, logs := observer.New(level)
	req = req.WithContext(logger.WithContext(req.Context(), zap.New(core)))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec, logs
}

// withTelemetry gives opts a tracer provider that records every ended span and a meter provider with
// the production views, whose points the returned reader collects.
func withTelemetry(opts webserver.Options) (webserver.Options, *tracetest.SpanRecorder, *sdkmetric.ManualReader) {
	recorder := tracetest.NewSpanRecorder()
	reader := sdkmetric.NewManualReader()
	opts.TracerProvider = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	opts.MeterProvider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(telemetry.Views()...))
	return opts, recorder, reader
}

// pointSets returns the label sets of every point the reader collected, by metric name.
func pointSets(t *testing.T, reader *sdkmetric.ManualReader) map[string][]attribute.Set {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	sets := map[string][]attribute.Set{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sets[m.Name] = append(sets[m.Name], labelSets(t, m.Data)...)
		}
	}
	return sets
}

func labelSets(t *testing.T, data metricdata.Aggregation) []attribute.Set {
	t.Helper()
	var sets []attribute.Set
	switch d := data.(type) {
	case metricdata.Histogram[float64]:
		for _, p := range d.DataPoints {
			sets = append(sets, p.Attributes)
		}
	case metricdata.Histogram[int64]:
		for _, p := range d.DataPoints {
			sets = append(sets, p.Attributes)
		}
	case metricdata.Sum[int64]:
		for _, p := range d.DataPoints {
			sets = append(sets, p.Attributes)
		}
	default:
		t.Fatalf("unexpected aggregation %T", data)
	}
	return sets
}

func keysOf(set attribute.Set) []string {
	var keys []string
	for _, kv := range set.ToSlice() {
		keys = append(keys, string(kv.Key))
	}
	return keys
}

func labelValue(set attribute.Set, key string) string {
	value, _ := set.Value(attribute.Key(key))
	return value.String()
}

// onlySpan returns the one span the recorder ended.
func onlySpan(t *testing.T, recorder *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	return spans[0]
}

func spanAttribute(span sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.String()
		}
	}
	return ""
}

// occurrences counts how many times a line carries key: a field added twice is written twice.
func occurrences(line observer.LoggedEntry, key string) int {
	count := 0
	for _, field := range line.Context {
		if field.Key == key {
			count++
		}
	}
	return count
}

// serveInBackground sends a GET through the router on its own goroutine.
func serveInBackground(srv *webserver.Server, path string) {
	go srv.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
}

// echoBody is the request type of the route that reads a body.
type echoBody struct {
	Name string `json:"name" zog:"name"`
}

var echoSchema = z.Struct(z.Shape{"Name": z.String().Required()})

func echoRoute(w http.ResponseWriter, r *http.Request) error {
	var body echoBody
	if err := handlers.Decode(r, &body); err != nil {
		return err
	}
	if err := handlers.ValidationError(echoSchema.Validate(&body)); err != nil {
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
			provider, reader := webservertest.NewMeterProvider()
			opts := testOptions(func(r chi.Router) {
				r.Get("/block", block.route)
				r.Get("/wait", handlers.Handle(func(_ http.ResponseWriter, r *http.Request) error {
					<-r.Context().Done()
					return r.Context().Err()
				}))
			})
			opts.MaxInFlight = 1
			opts.RequestTimeout = 10 * time.Millisecond
			opts.MeterProvider = provider
			srv := webserver.New(opts)

			tt.send(t, srv, block)

			assert.Equal(t, tt.want, webservertest.RejectedCounts(t, reader))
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
	srv := webserver.New(webserver.Options{
		Routes:        func(r chi.Router) { r.Post("/echo", handlers.Handle(echoWithinDeadline)) },
		Authenticator: webservertest.AdminAuthenticator{},
	})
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

func TestAPIRequestsGetOneServerSpanWhoseIDsAreOnTheirLinesAndOtherPathsGetNone(t *testing.T) {
	tests := []struct {
		name         string
		path         string
		wantSpans    int
		wantMessages []string
	}{
		{"unknown api path", "/api/v1/nope", 1, []string{"request"}},
		{"failing api handler", "/api/v1/fail", 1, []string{"request failed", "request"}},
		{"livez", "/livez", 0, []string{"request"}},
		{"readyz", "/readyz", 0, []string{"request"}},
		{"path that only starts like the api", "/api/v10", 0, []string{"request"}},
	}
	failing := handlers.Handle(func(http.ResponseWriter, *http.Request) error { return errors.New("db down") })
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, recorder, _ := withTelemetry(testOptions(func(r chi.Router) { r.Get("/fail", failing) }))
			srv := webserver.New(opts)

			_, logs := serve(srv, zapcore.DebugLevel, http.MethodGet, tt.path)

			spans := recorder.Ended()
			require.Len(t, spans, tt.wantSpans)
			wantIDs := map[string]any{"trace_id": nil, "span_id": nil}
			if tt.wantSpans == 1 {
				assert.Equal(t, trace.SpanKindServer, spans[0].SpanKind())
				wantIDs = map[string]any{"trace_id": spans[0].SpanContext().TraceID().String(), "span_id": spans[0].SpanContext().SpanID().String()}
			}
			var messages []string
			for _, line := range logs.All() {
				messages = append(messages, line.Message)
				fields := line.ContextMap()
				assert.Equal(t, wantIDs, map[string]any{"trace_id": fields["trace_id"], "span_id": fields["span_id"]}, "line %q", line.Message)
			}
			assert.Equal(t, tt.wantMessages, messages)
		})
	}
}

func TestAClientTraceparentIsOnlyALinkOfANewTrace(t *testing.T) {
	const clientTraceID = "0af7651916cd43dd8448eb211c80319c"
	opts, recorder, _ := withTelemetry(testOptions(nil))
	srv := webserver.New(opts)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/nope", nil)
	req.Header.Set("traceparent", "00-"+clientTraceID+"-b7ad6b7169203331-01")

	_, logs := serveRequest(srv, zapcore.InfoLevel, req)

	span := onlySpan(t, recorder)
	assert.NotEqual(t, clientTraceID, span.SpanContext().TraceID().String())
	assert.False(t, span.Parent().IsValid(), "the client's span must not be the parent")
	require.Len(t, span.Links(), 1)
	assert.Equal(t, clientTraceID, span.Links()[0].SpanContext.TraceID().String())
	accessLines := logs.FilterMessage("request").All()
	require.Len(t, accessLines, 1)
	assert.Equal(t, span.SpanContext().TraceID().String(), accessLines[0].ContextMap()["trace_id"])
}

func TestSpansAndRequestMetricsAreNamedByTheRouteWithOnlyMethodStatusAndRouteLabels(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		isLoadShed bool
		wantStatus int
		wantRoute  string
	}{
		{"matched route", http.MethodGet, "/api/v1/items/42", false, http.StatusOK, "/api/v1/items/{id}"},
		{"unknown api path", http.MethodGet, "/api/v1/nope", false, http.StatusNotFound, "/api/v1/*"},
		{"wrong method", http.MethodPost, "/api/v1/items/42", false, http.StatusMethodNotAllowed, "/api/v1/*"},
		{"bare api root", http.MethodGet, "/api/v1", false, http.StatusNotFound, "/api/v1"},
		{"load-shed request", http.MethodGet, "/api/v1/items/42", true, http.StatusServiceUnavailable, "/api/v1/*"},
	}
	wantMetrics := []string{"http.server.request.duration", "http.server.request.body.size", "http.server.response.body.size", "http.rejected"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			block := newBlocker(t)
			opts, recorder, reader := withTelemetry(testOptions(func(r chi.Router) {
				r.Get("/items/{id}", okRoute)
				r.Get("/block", block.route)
			}))
			opts.MaxInFlight = 1
			srv := webserver.New(opts)
			if tt.isLoadShed {
				serveInBackground(srv, "/api/v1/block")
				waitFor(t, block.started, "the request that fills the load shed")
			}
			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
			req.Host = "evil.example"

			rec, _ := serveRequest(srv, zapcore.InfoLevel, req)

			require.Equal(t, tt.wantStatus, rec.Code)
			span := onlySpan(t, recorder)
			assert.Equal(t, tt.method+" "+tt.wantRoute, span.Name())
			assert.Equal(t, tt.wantRoute, spanAttribute(span, "http.route"))
			points := pointSets(t, reader)
			assert.ElementsMatch(t, wantMetrics, slices.Collect(maps.Keys(points)))
			for name, sets := range points {
				for _, set := range sets {
					if name == "http.rejected" {
						assert.Equal(t, []string{"reason"}, keysOf(set))
						continue
					}
					assert.Equal(t, []string{"http.request.method", "http.response.status_code", "http.route"}, keysOf(set), name)
					assert.Equal(t, tt.wantRoute, labelValue(set, "http.route"), name)
				}
			}
		})
	}
}

func TestAPanicInsideTheSpanIsLoggedWithItsIDsMeasuredAndMarkedAsAnError(t *testing.T) {
	tests := []struct {
		name       string
		route      http.HandlerFunc
		wantStatus int
		wantCode   string // the problem code when the panic came before the response
		wantBody   string // the body already sent when it came after
	}{
		{"panic before writing", panicRoute, http.StatusInternalServerError, "internal", ""},
		{
			"panic after writing 200 partial",
			func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("partial"))
				panic("late")
			},
			http.StatusOK, "", "partial",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, recorder, reader := withTelemetry(testOptions(func(r chi.Router) { r.Get("/boom", tt.route) }))
			srv := webserver.New(opts)

			rec, logs := serve(srv, zapcore.InfoLevel, http.MethodGet, "/api/v1/boom")

			require.Equal(t, tt.wantStatus, rec.Code)
			if tt.wantCode != "" {
				assert.Equal(t, tt.wantCode, decodeProblem(t, rec)["code"])
			} else {
				assert.Equal(t, tt.wantBody, rec.Body.String(), "no problem body may follow what was already sent")
			}
			span := onlySpan(t, recorder)
			assert.Equal(t, codes.Error, span.Status().Code)
			traceID := span.SpanContext().TraceID().String()

			errorLines := logs.FilterLevelExact(zap.ErrorLevel).All()
			require.Len(t, errorLines, 1)
			panicLine := errorLines[0].ContextMap()
			assert.Equal(t, "panic recovered", errorLines[0].Message)
			assert.Equal(t, traceID, panicLine["trace_id"])
			assert.Equal(t, span.SpanContext().SpanID().String(), panicLine["span_id"])
			id := rec.Header().Get("X-Request-ID")
			require.NotEmpty(t, id)
			assert.Equal(t, id, panicLine["request_id"])
			assert.Equal(t, 1, occurrences(errorLines[0], "request_id"))

			accessLines := logs.FilterMessage("request").All()
			require.Len(t, accessLines, 1)
			assert.EqualValues(t, tt.wantStatus, accessLines[0].ContextMap()["status"])
			assert.Equal(t, traceID, accessLines[0].ContextMap()["trace_id"])

			durations := pointSets(t, reader)["http.server.request.duration"]
			require.Len(t, durations, 1)
			assert.Equal(t, strconv.Itoa(tt.wantStatus), labelValue(durations[0], "http.response.status_code"))
			assert.Equal(t, "/api/v1/boom", labelValue(durations[0], "http.route"))
		})
	}
}
