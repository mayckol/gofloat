// Package webservertest gives webserver tests a real http.rejected counter and reads its counts back.
package webservertest

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// NewMeterProvider returns a meter provider and the reader that collects what it records.
func NewMeterProvider() (*sdkmetric.MeterProvider, *sdkmetric.ManualReader) {
	reader := sdkmetric.NewManualReader()
	return sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), reader
}

// WithRejectedCounter returns a context that carries a real http.rejected counter, and the reader
// that collects it.
func WithRejectedCounter() (context.Context, *sdkmetric.ManualReader) {
	provider, reader := NewMeterProvider()
	return handlers.WithRejected(context.Background(), handlers.NewRejectedCounter(provider)), reader
}

// RejectedCounts returns the http.rejected count of every reason the reader has seen.
func RejectedCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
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
