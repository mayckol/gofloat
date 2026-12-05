//go:build integration

package cmd_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/testbin"
)

const apiPkg = "github.com/mayckol/gofloat/cmd/api"

// Both binaries load the config and log the same way, so one set of tests runs against each.
var binaries = []struct {
	service    string
	pkg        string
	servesHTTP bool
}{
	{"api", apiPkg, true},
	{"worker", "github.com/mayckol/gofloat/cmd/worker", false},
}

func TestInvalidLogLevelExitsWithOneJSONErrorLineOnStderr(t *testing.T) {
	for _, bin := range binaries {
		t.Run(bin.service, func(t *testing.T) {
			stdout, stderr, exitCode := testbin.RunBinary(t, bin.pkg, t.TempDir(), []string{"LOG_LEVEL=loud"})

			assert.Equal(t, 1, exitCode)
			assert.Empty(t, stdout, "no starting line may be written before the config is valid")
			line := testbin.OneJSONLine(t, stderr)
			assert.Equal(t, "error", line["level"])
			assert.Equal(t, "invalid config", line["msg"])
			assert.Equal(t, "LOG_LEVEL: must be one of debug info warn error", line["error"])
			ts, isString := line["ts"].(string)
			require.True(t, isString, "ts is not a string: %v", line["ts"])
			_, err := time.Parse(time.RFC3339Nano, ts)
			require.NoError(t, err, "ts is not RFC 3339")
			assert.True(t, strings.HasSuffix(ts, "Z"), "ts %s is not UTC", ts)
		})
	}
}

func TestStartsIgnoresADotEnvFileAndStopsWithExitZeroOnSIGTERM(t *testing.T) {
	for _, bin := range binaries {
		t.Run(bin.service, func(t *testing.T) {
			workDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("LOG_LEVEL=loud\n"), 0o600))
			port := testbin.FreePort(t)
			p := testbin.StartBinary(t, bin.pkg, workDir, []string{"HTTP_PORT=" + strconv.Itoa(port)})

			starting := p.WaitForLog("starting", testbin.Bound)
			assert.Equal(t, "info", starting["level"])
			assert.Equal(t, bin.service, starting["service"])
			if bin.servesHTTP {
				status, requestID := getLivez(t, port)
				assert.Equal(t, http.StatusOK, status)
				assert.NotEmpty(t, requestID, "/livez must answer with an X-Request-ID")
			}
			p.Signal(syscall.SIGTERM)
			stdout, stderr, exitCode := p.Wait(testbin.Bound)

			assert.Equal(t, 0, exitCode)
			assert.Empty(t, stderr)
			lines := jsonLines(t, stdout)
			assert.Equal(t, "stopped", lines[len(lines)-1]["msg"], "stopped must be the last line")
		})
	}
}

// A long delay, so the process can only still be running because it waits for SHUTDOWN_DRAIN_DELAY:
// with the 3 s default it would have exited before the second check.
func TestAPIRefusesNewConnectionsAndKeepsRunningForTheDrainDelayAfterSIGTERM(t *testing.T) {
	port := testbin.FreePort(t)
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), []string{"HTTP_PORT=" + strconv.Itoa(port), "SHUTDOWN_DRAIN_DELAY=1m"})
	p.WaitForLog("starting", testbin.Bound)

	p.Signal(syscall.SIGTERM)
	require.Eventually(t, func() bool { return connectRefused(t, port) }, testbin.Bound, 10*time.Millisecond,
		"a new connection must be refused after SIGTERM")

	assert.True(t, p.RunningAfter(0), "the api must still run when it starts refusing connections")
	assert.True(t, p.RunningAfter(4*time.Second), "the api must still run 4 s after SIGTERM with SHUTDOWN_DRAIN_DELAY=1m")
	assert.True(t, connectRefused(t, port), "new connections must stay refused during the drain delay")
}

// connectRefused reports whether a TCP connect to the api at port is refused.
func connectRefused(t *testing.T, port int) bool {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return errors.Is(err, syscall.ECONNREFUSED)
	}
	_ = conn.Close()
	return false
}

func TestAPIExitsWithOneJSONErrorLineWhenItsPortIsTaken(t *testing.T) {
	taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = taken.Close() })
	_, port, err := net.SplitHostPort(taken.Addr().String())
	require.NoError(t, err)

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), []string{"HTTP_PORT=" + port})
	_, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
	assert.Contains(t, line["error"], "address already in use")
}

func TestHealthcheckExitsZeroWhileTheAPIIsLive(t *testing.T) {
	env := []string{"HTTP_PORT=" + strconv.Itoa(testbin.FreePort(t))}
	api := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	api.WaitForLog("starting", testbin.Bound)

	check := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "healthcheck")
	stdout, stderr, exitCode := check.Wait(testbin.Bound)

	assert.Equal(t, 0, exitCode)
	assert.Empty(t, stdout, "the healthcheck must not start a server")
	assert.Empty(t, stderr)
}

func TestHealthcheckExitsOneWithOneJSONErrorLineWhenNothingListens(t *testing.T) {
	env := []string{"HTTP_PORT=" + strconv.Itoa(testbin.FreePort(t))}

	check := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "healthcheck")
	stdout, stderr, exitCode := check.Wait(3 * time.Second)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "the healthcheck must not start a server")
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
}

func TestAnUnknownArgumentExitsOneWithOneJSONLineNamingHealthcheck(t *testing.T) {
	env := []string{"HTTP_PORT=" + strconv.Itoa(testbin.FreePort(t))}

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "bogus")
	stdout, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "no server may start")
	line := testbin.OneJSONLine(t, stderr)
	assert.Contains(t, line["error"], "healthcheck")
}

// getLivez returns the status and the X-Request-ID of GET /livez on the api at port.
func getLivez(t *testing.T, port int) (status int, requestID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testbin.Bound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/livez", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, resp.Header.Get("X-Request-ID")
}

// jsonLines decodes every line of out, which must hold one JSON object per line.
func jsonLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for text := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &line), "line is not a JSON object: %s", text)
		lines = append(lines, line)
	}
	return lines
}
