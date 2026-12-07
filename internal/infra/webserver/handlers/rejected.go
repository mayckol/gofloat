package handlers

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

type rejectedKey struct{}

// NewRejectedCounter creates the http.rejected counter on provider, labelled by the reason, which is
// the code of the problem the client got. It adds 0 for the overload and timeout reasons, so both
// series are exported from startup and the first rejection shows as an increase.
func NewRejectedCounter(provider metric.MeterProvider) metric.Int64Counter {
	// The name is fixed and valid, so creating the instrument never fails.
	counter, _ := provider.Meter("github.com/mayckol/gofloat/internal/infra/webserver").Int64Counter(
		"http.rejected",
		metric.WithUnit("{request}"),
		metric.WithDescription("Requests the server refused to serve, by reason."),
	)
	for _, reason := range []string{overloadedProblem.code, timeoutProblem.code} {
		counter.Add(context.Background(), 0, reasonAttribute(reason))
	}
	return counter
}

// WithRejected returns a child context that carries counter.
func WithRejected(ctx context.Context, counter metric.Int64Counter) context.Context {
	return context.WithValue(ctx, rejectedKey{}, counter)
}

// CountRejected adds 1 with reason to the counter ctx carries. A context that carries none counts nowhere.
func CountRejected(ctx context.Context, reason string) {
	counter, ok := ctx.Value(rejectedKey{}).(metric.Int64Counter)
	if !ok {
		counter = noop.Int64Counter{}
	}
	counter.Add(ctx, 1, reasonAttribute(reason))
}

func reasonAttribute(reason string) metric.AddOption {
	return metric.WithAttributes(attribute.String("reason", reason))
}
