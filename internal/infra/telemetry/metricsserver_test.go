package telemetry_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/telemetry"
)

func TestMetricsServerServesOnlyTheScrapeAndStopsCleanly(t *testing.T) {
	tel, err := telemetry.Setup("worker", "", zap.NewNop())
	require.NoError(t, err)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := telemetry.NewMetricsServer(listener, tel.MetricsHandler())
	served := make(chan error, 1)
	go func() { served <- srv.Serve() }()
	base := "http://" + listener.Addr().String()

	status, contentType, body := get(t, base+"/metrics")
	host, err := os.Hostname()
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, contentType, "text/plain")
	assert.Contains(t, body, "target_info{")
	assert.Contains(t, body, `service_name="worker"`)
	assert.Contains(t, body, `service_instance_id="`+host+`"`)

	for _, path := range []string{"/", "/livez", "/api/v1/metrics"} {
		status, _, _ := get(t, base+path)
		assert.Equal(t, http.StatusNotFound, status, "GET %s", path)
	}

	require.NoError(t, srv.Shutdown(context.Background()))
	assert.NoError(t, <-served, "Serve after Shutdown")
}

func get(t *testing.T, url string) (status int, contentType, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(raw)
}
