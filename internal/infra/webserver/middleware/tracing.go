package middleware

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Tracing gives every /api/v1 request a server span and records the otelhttp request metrics.
// It must run after RequestID and before AccessLog, so the access line and every line logged
// through logger.FromContext carry the span's ids. The probes and any other path are not traced.
//
// A client's traceparent never becomes the parent: the span starts a new trace and keeps the
// client's context only as a link, so callers cannot choose the server's trace ids.
func Tracing(tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) func(http.Handler) http.Handler {
	traced := otelhttp.NewMiddleware("api",
		otelhttp.WithTracerProvider(tracerProvider),
		otelhttp.WithMeterProvider(meterProvider),
		otelhttp.WithPropagators(propagation.TraceContext{}),
		otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return true }),
		otelhttp.WithFilter(isAPIPath),
	)
	return func(next http.Handler) http.Handler {
		return traced(nameByRoute(next))
	}
}

func isAPIPath(r *http.Request) bool {
	return r.URL.Path == "/api/v1" || strings.HasPrefix(r.URL.Path, "/api/v1/")
}

// nameByRoute names the span "<METHOD> <route pattern>" and puts http.route on the span and on the
// otelhttp metrics, once chi has routed the request. otelhttp cannot read the route itself: the
// pattern chi finds is never on the request otelhttp holds. An unmatched /api/v1 path, a 405 and a
// load-shed 503 all get /api/v1/*, so a raw path never becomes a name or a label.
func nameByRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		route := chi.RouteContext(r.Context()).RoutePattern()
		span := trace.SpanFromContext(r.Context())
		span.SetName(r.Method + " " + route)
		span.SetAttributes(attribute.String("http.route", route))
		labeler, _ := otelhttp.LabelerFromContext(r.Context())
		labeler.Add(attribute.String("http.route", route))
	})
}
