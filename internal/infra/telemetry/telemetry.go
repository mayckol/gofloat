// Package telemetry builds the OpenTelemetry tracer and meter providers of a process and the handler
// Prometheus scrapes.
package telemetry

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otelprometheus "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// Telemetry holds the providers of a process. Its closers flush and stop them.
type Telemetry struct {
	tracerProvider *sdktrace.TracerProvider
	meterProvider  *sdkmetric.MeterProvider
	metricsHandler http.Handler
}

// Setup builds the providers of service. Every span is sampled. When endpoint is set, spans are sent
// in batches over OTLP/HTTP to <endpoint>/v1/traces; when it is empty, no exporter is built and no
// connection is ever tried, but spans still record. Metrics are served by MetricsHandler.
//
// Setup also makes W3C TraceContext the only propagator, and sends every OTel error to log at debug
// level as "telemetry error", so an unreachable collector never writes to stderr.
func Setup(service, endpoint string, log *zap.Logger) (*Telemetry, error) {
	setGlobals(log)

	res, err := newResource(service)
	if err != nil {
		return nil, err
	}
	tracerProvider, err := newTracerProvider(res, endpoint)
	if err != nil {
		return nil, err
	}
	meterProvider, metricsHandler, err := newMeterProvider(res)
	if err != nil {
		return nil, err
	}
	return &Telemetry{tracerProvider: tracerProvider, meterProvider: meterProvider, metricsHandler: metricsHandler}, nil
}

// Views keep the labels of the HTTP metrics to fixed sets: method, status and route on the
// http.server.* instruments, and reason on http.rejected. No header and no raw path becomes a label.
func Views() []sdkmetric.View {
	return []sdkmetric.View{
		sdkmetric.NewView(
			sdkmetric.Instrument{Name: "http.server.*"},
			sdkmetric.Stream{AttributeFilter: attribute.NewAllowKeysFilter("http.request.method", "http.response.status_code", "http.route")},
		),
		sdkmetric.NewView(
			sdkmetric.Instrument{Name: "http.rejected"},
			sdkmetric.Stream{AttributeFilter: attribute.NewAllowKeysFilter("reason")},
		),
	}
}

func (t *Telemetry) TracerProvider() trace.TracerProvider {
	return t.tracerProvider
}

func (t *Telemetry) MeterProvider() metric.MeterProvider {
	return t.meterProvider
}

// MetricsHandler serves the meter provider's metrics in the Prometheus text format.
func (t *Telemetry) MetricsHandler() http.Handler {
	return t.metricsHandler
}

// CloseTracer flushes the pending spans and stops the tracer provider. An export that fails or times
// out is logged at debug level: losing spans must not make the process exit 1.
func (t *Telemetry) CloseTracer(ctx context.Context) error {
	if err := t.tracerProvider.Shutdown(ctx); err != nil {
		otel.Handle(err)
	}
	return nil
}

// CloseMeter stops the meter provider. Like CloseTracer, it never returns an error.
func (t *Telemetry) CloseMeter(ctx context.Context) error {
	if err := t.meterProvider.Shutdown(ctx); err != nil {
		otel.Handle(err)
	}
	return nil
}

func setGlobals(log *zap.Logger) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		log.Debug("telemetry error", zap.Error(err))
	}))
	otel.SetLogger(funcr.New(func(_, args string) {
		log.Debug("telemetry error", zap.String("detail", args))
	}, funcr.Options{}))
}

func newResource(service string) (*resource.Resource, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("hostname: %w", err)
	}
	return resource.NewSchemaless(
		attribute.String("service.name", service),
		attribute.String("service.instance.id", host),
	), nil
}

func newTracerProvider(res *resource.Resource, endpoint string) (*sdktrace.TracerProvider, error) {
	opts := []sdktrace.TracerProviderOption{sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithResource(res)}
	if endpoint == "" {
		return sdktrace.NewTracerProvider(opts...), nil
	}
	exporter, err := newExporter(endpoint)
	if err != nil {
		return nil, err
	}
	// The export timeout stays under the 2 s the closers share, so the flush on stop is bounded.
	opts = append(opts, sdktrace.WithBatcher(exporter, sdktrace.WithExportTimeout(time.Second)))
	return sdktrace.NewTracerProvider(opts...), nil
}

// newExporter posts to <endpoint>/v1/traces, the path the OTel spec adds to the generic endpoint.
func newExporter(endpoint string) (sdktrace.SpanExporter, error) {
	tracesURL, err := url.JoinPath(endpoint, "v1/traces")
	if err != nil {
		return nil, fmt.Errorf("traces endpoint: %w", err)
	}
	exporter, err := otlptracehttp.New(context.Background(), otlptracehttp.WithEndpointURL(tracesURL))
	if err != nil {
		return nil, fmt.Errorf("traces exporter: %w", err)
	}
	return exporter, nil
}

// newMeterProvider registers the Prometheus exporter on a registry of its own, so the scrape holds
// only this provider's metrics and two providers never collide.
func newMeterProvider(res *resource.Resource) (*sdkmetric.MeterProvider, http.Handler, error) {
	registry := prometheus.NewRegistry()
	exporter, err := otelprometheus.New(otelprometheus.WithRegisterer(registry))
	if err != nil {
		return nil, nil, fmt.Errorf("prometheus exporter: %w", err)
	}
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(exporter),
		sdkmetric.WithView(Views()...),
	)
	return provider, promhttp.HandlerFor(registry, promhttp.HandlerOpts{}), nil
}
