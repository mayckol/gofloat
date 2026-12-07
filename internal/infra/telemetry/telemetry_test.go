package telemetry_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/telemetry"
)

type export struct {
	method, path string
	body         []byte
}

// fakeCollector records every request it gets and answers 200 with an empty body.
func fakeCollector(t *testing.T) (*httptest.Server, chan export) {
	t.Helper()
	exports := make(chan export, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		exports <- export{method: r.Method, path: r.URL.Path, body: body}
	}))
	t.Cleanup(srv.Close)
	return srv, exports
}

func TestCloseTracerPostsThePendingSpansToTheTracesPathOfTheEndpoint(t *testing.T) {
	srv, exports := fakeCollector(t)
	tests := []struct {
		name     string
		endpoint string
	}{
		{name: "bare endpoint", endpoint: srv.URL},
		{name: "endpoint with a trailing slash", endpoint: srv.URL + "/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tel, err := telemetry.Setup("worker", tt.endpoint, zap.NewNop())
			require.NoError(t, err)
			_, span := tel.TracerProvider().Tracer("test").Start(context.Background(), "relay")
			span.End()
			traceID := span.SpanContext().TraceID()

			require.NoError(t, tel.CloseTracer(context.Background()))

			select {
			case got := <-exports:
				assert.Equal(t, http.MethodPost, got.method)
				assert.Equal(t, "/v1/traces", got.path, "endpoint %q", tt.endpoint)
				assert.True(t, bytes.Contains(got.body, traceID[:]), "body lacks trace id %s", traceID)
				assert.True(t, bytes.Contains(got.body, []byte("worker")), "body lacks the service name")
			default:
				t.Fatalf("endpoint %q: CloseTracer returned before any span was exported", tt.endpoint)
			}
		})
	}
}

func TestAnEmptyEndpointRecordsSpansButNeverExports(t *testing.T) {
	srv, exports := fakeCollector(t)
	// The SDK's own exporter would read this variable; an empty endpoint must build no exporter at all.
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)

	tel, err := telemetry.Setup("api", "", zap.NewNop())
	require.NoError(t, err)
	_, span := tel.TracerProvider().Tracer("test").Start(context.Background(), "GET /api/v1/*")
	assert.True(t, span.IsRecording(), "spans must record so log lines get their trace ids")
	span.End()

	require.NoError(t, tel.CloseTracer(context.Background()))
	select {
	case got := <-exports:
		t.Fatalf("empty endpoint exported %s %s", got.method, got.path)
	default:
	}
}

func TestClosersReturnNilAndLogOnlyDebugLinesWhenTheCollectorFails(t *testing.T) {
	tests := []struct {
		name     string
		endpoint func(t *testing.T) string
	}{
		{name: "refused port", endpoint: refusedEndpoint},
		{name: "collector that never answers", endpoint: hangingEndpoint},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			tel, err := telemetry.Setup("api", tt.endpoint(t), zap.New(core))
			require.NoError(t, err)
			_, span := tel.TracerProvider().Tracer("test").Start(context.Background(), "GET /api/v1/x")
			span.End()

			// The closers share a 2 s context in lifecycle.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			assert.NoError(t, tel.CloseTracer(ctx))
			assert.NoError(t, tel.CloseMeter(ctx))

			require.NotZero(t, logs.Len(), "the export error was dropped instead of logged")
			for _, entry := range logs.All() {
				assert.Equal(t, zapcore.DebugLevel, entry.Level, "line %q", entry.Message)
				assert.Equal(t, "telemetry error", entry.Message)
			}
		})
	}
}

func refusedEndpoint(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return "http://" + addr
}

func hangingEndpoint(t *testing.T) string {
	t.Helper()
	// The handler never reads the body, so the server does not notice the client hanging up:
	// release it before Close, which waits for every handler.
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv.URL
}

func TestViewsKeepOnlyTheFixedLabelsOfTheHTTPMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(telemetry.Views()...))
	meter := provider.Meter("test")
	ctx := context.Background()

	served := metric.WithAttributes(
		attribute.String("http.request.method", "GET"),
		attribute.Int("http.response.status_code", 200),
		attribute.String("http.route", "/api/v1/items/{id}"),
		attribute.String("server.address", "evil.example"),
		attribute.String("url.scheme", "http"),
	)
	duration, err := meter.Float64Histogram("http.server.request.duration")
	require.NoError(t, err)
	duration.Record(ctx, 0.01, served)
	bodySize, err := meter.Int64Histogram("http.server.response.body.size")
	require.NoError(t, err)
	bodySize.Record(ctx, 42, served)
	rejected, err := meter.Int64Counter("http.rejected")
	require.NoError(t, err)
	rejected.Add(ctx, 1, metric.WithAttributes(
		attribute.String("reason", "server.overloaded"),
		attribute.String("server.address", "evil.example"),
	))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))

	want := map[string][]string{
		"http.server.request.duration":   {"http.request.method", "http.response.status_code", "http.route"},
		"http.server.response.body.size": {"http.request.method", "http.response.status_code", "http.route"},
		"http.rejected":                  {"reason"},
	}
	got := map[string][]string{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			got[m.Name] = pointKeys(t, m.Data)
		}
	}
	assert.Equal(t, want, got)
}

// pointKeys returns the label keys of the single point of data.
func pointKeys(t *testing.T, data metricdata.Aggregation) []string {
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
	require.Len(t, sets, 1)
	var keys []string
	for _, kv := range sets[0].ToSlice() {
		keys = append(keys, string(kv.Key))
	}
	slices.Sort(keys)
	return keys
}
