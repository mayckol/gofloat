//go:build integration

package cmd_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testbin"
	"github.com/mayckol/gofloat/internal/testdb"
)

const (
	apiPkg    = "github.com/mayckol/gofloat/cmd/api"
	workerPkg = "github.com/mayckol/gofloat/cmd/worker"
)

// Both binaries load the config and log the same way, so one set of tests runs against each.
var binaries = []struct {
	service    string
	pkg        string
	servesHTTP bool
}{
	{"api", apiPkg, true},
	{"worker", workerPkg, false},
}

func TestInvalidLogLevelExitsWithOneJSONErrorLineOnStderr(t *testing.T) {
	for _, bin := range binaries {
		t.Run(bin.service, func(t *testing.T) {
			stdout, stderr, exitCode := testbin.RunBinary(t, bin.pkg, t.TempDir(), withDatabase(t, "LOG_LEVEL=loud", freeMetricsPort(t)))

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

// The relay's lock keeps one pooled connection, so the worker needs a second one for everything else.
func TestWorkerRefusesToStartWithOneDatabaseConnection(t *testing.T) {
	env := withDatabase(t, "DB_MAX_CONNS=1", "HTTP_MAX_IN_FLIGHT=1", freeMetricsPort(t))
	stdout, stderr, exitCode := testbin.RunBinary(t, workerPkg, t.TempDir(), env)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "no starting line may be written")
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "invalid config", line["msg"])
	assert.Equal(t, "DB_MAX_CONNS: must be at least 2 for the worker", line["error"])
}

// The worker has no public port: its probes answer on the metrics port.
func TestWorkerAnswersItsProbesOnTheMetricsPort(t *testing.T) {
	_, databaseURL := testdb.New(t)
	metricsPort := testbin.FreePort(t)
	env := []string{"METRICS_PORT=" + strconv.Itoa(metricsPort), "DATABASE_URL=" + databaseURL,
		"KAFKA_BROKERS=127.0.0.1:" + strconv.Itoa(testbin.FreePort(t))}
	p := testbin.StartBinary(t, workerPkg, t.TempDir(), env)
	p.WaitForLog("starting", testbin.Bound)

	livez, _ := get(t, metricsPort, "/livez")
	status, body := get(t, metricsPort, "/readyz")

	assert.Equal(t, http.StatusOK, livez)
	assert.Equal(t, http.StatusServiceUnavailable, status, "/readyz body: %s", body)
	assert.Equal(t, "server.not_ready", problemCode(t, body))
	assert.Contains(t, body, `"detail":"Not ready: kafka."`, "Postgres answers; only Kafka is missing")
}

func TestStartsIgnoresADotEnvFileAndStopsWithExitZeroOnSIGTERM(t *testing.T) {
	for _, bin := range binaries {
		t.Run(bin.service, func(t *testing.T) {
			workDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("LOG_LEVEL=loud\n"), 0o600))
			port := testbin.FreePort(t)
			// An empty endpoint must export nothing, not fall back to the SDK's localhost:4318.
			env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(port), freeMetricsPort(t), "OTEL_EXPORTER_OTLP_ENDPOINT=")
			p := testbin.StartBinary(t, bin.pkg, workDir, env)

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
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), withDatabase(t, "HTTP_PORT="+strconv.Itoa(port), freeMetricsPort(t), "SHUTDOWN_DRAIN_DELAY=1m"))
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

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), withDatabase(t, "HTTP_PORT="+port, freeMetricsPort(t)))
	_, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
	assert.Contains(t, line["error"], "address already in use")
}

func TestExitsWithOneJSONErrorLineWhenTheMetricsPortIsTaken(t *testing.T) {
	for _, bin := range binaries {
		t.Run(bin.service, func(t *testing.T) {
			taken, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = taken.Close() })
			_, port, err := net.SplitHostPort(taken.Addr().String())
			require.NoError(t, err)

			env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)), "METRICS_PORT="+port)
			p := testbin.StartBinary(t, bin.pkg, t.TempDir(), env)
			stdout, stderr, exitCode := p.Wait(testbin.Bound)

			assert.Equal(t, 1, exitCode)
			assert.NotContains(t, stdout, `"starting"`, "the binary must not start without its metrics port")
			line := testbin.OneJSONLine(t, stderr)
			assert.Equal(t, "error", line["level"])
			assert.Contains(t, line["error"], "address already in use")
		})
	}
}

// Prometheus scrapes each process on METRICS_PORT; the public port must not serve the metrics.
func TestServesMetricsOnTheMetricsPortOnly(t *testing.T) {
	rejectedAtZero := []*regexp.Regexp{
		regexp.MustCompile(`(?m)^http_rejected_total\{[^}]*reason="server\.overloaded"[^}]*\} 0$`),
		regexp.MustCompile(`(?m)^http_rejected_total\{[^}]*reason="request\.timeout"[^}]*\} 0$`),
	}
	for _, bin := range binaries {
		t.Run(bin.service, func(t *testing.T) {
			httpPort, metricsPort := testbin.FreePort(t), testbin.FreePort(t)
			env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(httpPort), "METRICS_PORT="+strconv.Itoa(metricsPort))
			p := testbin.StartBinary(t, bin.pkg, t.TempDir(), env)
			p.WaitForLog("starting", testbin.Bound)

			status, contentType, body := scrape(t, metricsPort)

			assert.Equal(t, http.StatusOK, status, "body: %s", body)
			assert.True(t, strings.HasPrefix(contentType, "text/plain"), "content type %q", contentType)
			assert.Contains(t, body, "target_info{")
			assert.Contains(t, body, `service_name="`+bin.service+`"`)
			if !bin.servesHTTP {
				return
			}
			for _, series := range rejectedAtZero {
				assert.Regexp(t, series, body, "the rejection series must exist at 0 from startup")
			}
			publicStatus, publicBody := get(t, httpPort, "/metrics")
			assert.Equal(t, http.StatusNotFound, publicStatus)
			assert.Contains(t, publicBody, `"code":"route.not_found"`)
		})
	}
}

// The access line's trace must reach the collector at <endpoint>/v1/traces, flushed on SIGTERM.
func TestAPIExportsTheTraceOfTheAccessLineToTheCollectorOnSIGTERM(t *testing.T) {
	collector := newCollector(t)
	port := testbin.FreePort(t)
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(port), freeMetricsPort(t), "OTEL_EXPORTER_OTLP_ENDPOINT="+collector.url)
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	p.WaitForLog("starting", testbin.Bound)

	path := "/api/v1/nope-" + rand.Text()
	status, _ := get(t, port, path)
	access := p.WaitForLog("request", testbin.Bound)
	p.Signal(syscall.SIGTERM)
	_, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.Equal(t, http.StatusUnauthorized, status, "a keyless unknown /api/v1 path must not reveal a 404")
	require.Equal(t, path, access["path"])
	traceIDHex, isString := access["trace_id"].(string)
	require.True(t, isString, "the access line has no trace_id: %v", access)
	traceID, err := hex.DecodeString(traceIDHex)
	require.NoError(t, err)
	exports := collector.received()
	require.NotEmpty(t, exports, "the collector got no export")
	export := exports[len(exports)-1]
	assert.Equal(t, http.MethodPost, export.method)
	assert.Equal(t, "/v1/traces", export.path)
	assert.True(t, bytes.Contains(export.body, traceID), "the export lacks trace id %s", traceIDHex)
	assert.True(t, bytes.Contains(export.body, []byte("GET /api/v1/*")), "the export lacks the span name")
	// The protobuf of the resource attribute service.name = "api": "api" alone also matches the span name.
	serviceNameAPI := []byte("service.name\x12\x05\x0a\x03api")
	assert.True(t, bytes.Contains(export.body, serviceNameAPI), "the export lacks service.name api")
}

// An unreachable collector must stay quiet: debug lines only, nothing on stderr, and a clean stop.
// Postgres answers, so the key loader has no reason to warn either.
func TestAPIStopsCleanlyAndQuietlyWhenTheCollectorIsUnreachable(t *testing.T) {
	tests := []struct {
		name     string
		endpoint func(t *testing.T) string
	}{
		{name: "connection refused", endpoint: func(t *testing.T) string {
			return "http://127.0.0.1:" + strconv.Itoa(testbin.FreePort(t))
		}},
		{name: "collector never answers", endpoint: hangingCollector},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, databaseURL := testdb.New(t)
			port := testbin.FreePort(t)
			env := []string{"HTTP_PORT=" + strconv.Itoa(port), freeMetricsPort(t), "LOG_LEVEL=debug",
				"OTEL_EXPORTER_OTLP_ENDPOINT=" + tt.endpoint(t), "DATABASE_URL=" + databaseURL}
			p := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
			p.WaitForLog("starting", testbin.Bound)

			get(t, port, "/api/v1/x")
			p.WaitForLog("request", testbin.Bound)
			p.Signal(syscall.SIGTERM)
			stdout, stderr, exitCode := p.Wait(testbin.Bound)

			assert.Equal(t, 0, exitCode)
			assert.Empty(t, stderr)
			lines := jsonLines(t, stdout)
			telemetryErrors := 0
			for _, line := range lines {
				assert.NotContains(t, []any{"warn", "error"}, line["level"], "line: %v", line)
				if line["msg"] == "telemetry error" {
					telemetryErrors++
					assert.Equal(t, "debug", line["level"], "line: %v", line)
				}
			}
			assert.Positive(t, telemetryErrors, "the failed export must be logged at debug level")
			assert.Equal(t, "stopped", lines[len(lines)-1]["msg"], "stopped must be the last line")
		})
	}
}

func TestHealthcheckExitsZeroWhileTheAPIIsLive(t *testing.T) {
	// The same METRICS_PORT as the live api: the healthcheck must not bind it.
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)), freeMetricsPort(t))
	api := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	api.WaitForLog("starting", testbin.Bound)

	check := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "healthcheck")
	stdout, stderr, exitCode := check.Wait(testbin.Bound)

	assert.Equal(t, 0, exitCode)
	assert.Empty(t, stdout, "the healthcheck must not start a server")
	assert.Empty(t, stderr)
}

func TestHealthcheckExitsOneWithOneJSONErrorLineWhenNothingListens(t *testing.T) {
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)), freeMetricsPort(t))

	check := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "healthcheck")
	stdout, stderr, exitCode := check.Wait(3 * time.Second)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "the healthcheck must not start a server")
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
}

func TestAnUnknownArgumentExitsOneWithOneJSONLineNamingEveryCommand(t *testing.T) {
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)), freeMetricsPort(t))

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "bogus")
	stdout, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "no server may start")
	line := testbin.OneJSONLine(t, stderr)
	assert.Contains(t, line["error"], "healthcheck")
	assert.Contains(t, line["error"], "migrate")
}

// The keys load beside the server, so /readyz turns ready once the first load is done.
func TestReadyzTurnsReadyOnceTheKeysHaveLoadedWhilePostgresAnswers(t *testing.T) {
	_, databaseURL := testdb.New(t)
	port := testbin.FreePort(t)
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), []string{"HTTP_PORT=" + strconv.Itoa(port), freeMetricsPort(t), "DATABASE_URL=" + databaseURL})
	p.WaitForLog("starting", testbin.Bound)

	var last reply
	assert.Eventually(t, func() bool {
		last, _ = send(t.Context(), port, "/readyz", "")
		return last.status == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "/readyz never turned ready; last status %d, body %s", last.status, last.body)

	assert.JSONEq(t, `{"status":"ready"}`, last.body)
}

// TC-32: the api must start, stay alive and name both failing checks while Postgres is down, and
// the warnings it logs must not carry the password of DATABASE_URL. With no key list loaded, a
// well-formed key is told to retry, while a missing key or a bad checksum is still refused.
func TestAPIStartsWhilePostgresIsDownAndReadyzNamesItWithoutLeakingThePassword(t *testing.T) {
	password := "pw-" + rand.Text()
	port := testbin.FreePort(t)
	env := []string{"HTTP_PORT=" + strconv.Itoa(port), freeMetricsPort(t), "DATABASE_URL=" + closedDatabaseURL(t, password)}
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	p.WaitForLog("starting", testbin.Bound)
	key, _, err := entity.GenerateKey("live")
	require.NoError(t, err)

	livezStatus, _ := getLivez(t, port)
	asked := time.Now()
	status, body := get(t, port, "/readyz")
	took := time.Since(asked)
	warning := p.WaitForLog("readiness check failed", testbin.Bound)
	keyless := getWithKey(t, port, "/api/v1/vessels", "")
	wellFormed := getWithKey(t, port, "/api/v1/vessels", key)
	badChecksum := getWithKey(t, port, "/api/v1/vessels", withWrongChecksum(key))
	p.Signal(syscall.SIGTERM)
	stdout, stderr, _ := p.Wait(testbin.Bound)

	assert.Equal(t, http.StatusOK, livezStatus, "/livez must not depend on the database")
	assert.Equal(t, http.StatusServiceUnavailable, status, "/readyz body: %s", body)
	assert.Equal(t, "server.not_ready", problemCode(t, body))
	assert.Contains(t, body, `"detail":"Not ready: postgres, auth_keys."`)
	assert.Less(t, took, 3*time.Second, "/readyz must answer within its 2 s window")
	assert.Equal(t, "postgres", warning["check"])
	for name, got := range map[string]reply{"keyless": keyless, "bad checksum": badChecksum} {
		assert.Equal(t, http.StatusUnauthorized, got.status, "%s: body %s", name, got.body)
		assert.Equal(t, "auth.unauthenticated", problemCode(t, got.body), name)
		assert.Equal(t, `ApiKey realm="gofloat"`, got.header.Get("WWW-Authenticate"), name)
	}
	assert.Equal(t, http.StatusServiceUnavailable, wellFormed.status, "well-formed key: body %s", wellFormed.body)
	assert.Equal(t, "auth.unavailable", problemCode(t, wellFormed.body))
	assert.Equal(t, "1", wellFormed.header.Get("Retry-After"))
	assert.Empty(t, wellFormed.header.Get("WWW-Authenticate"))
	assert.NotContains(t, stdout, password)
	assert.NotContains(t, stderr, password)
}

// TC-37: the last use of a key is pending when Postgres goes away. The final write fails within its
// own limit and is logged once, and the stop stays clean: exit 0, nothing on stderr, and the span of
// the request still reaches the collector.
func TestAPIStopsCleanlyWhenTheFinalLastUsedWriteFails(t *testing.T) {
	postgres := testdb.NewStoppable(t)
	key := issueAdminKey(t, postgres.URL)
	secret := strings.Split(key, "_")[3]
	collector := newCollector(t)
	port := testbin.FreePort(t)
	env := []string{"HTTP_PORT=" + strconv.Itoa(port), freeMetricsPort(t), "DATABASE_URL=" + postgres.URL,
		"AUTH_REFRESH_INTERVAL=1m", "OTEL_EXPORTER_OTLP_ENDPOINT=" + collector.url}
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	p.WaitForLog("starting", testbin.Bound)

	// Until the first load, a well-formed key gets 503; the first answer after it records the use.
	var last reply
	require.Eventually(t, func() bool {
		last, _ = send(t.Context(), port, "/api/v1/final-write", key)
		return last.status != 0 && last.status != http.StatusServiceUnavailable
	}, 10*time.Second, 50*time.Millisecond, "the key was never judged; last status %d", last.status)
	postgres.Stop(t)
	p.Signal(syscall.SIGTERM)
	stdout, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 0, exitCode)
	assert.Empty(t, stderr)
	assert.Equal(t, http.StatusNotFound, last.status, "an authenticated caller gets the 404 of the unknown path; body %s", last.body)
	assert.NotContains(t, stdout, secret)
	lines := jsonLines(t, stdout)
	var warnings []map[string]any
	var access map[string]any
	for _, line := range lines {
		if line["level"] == "warn" {
			warnings = append(warnings, line)
		}
		if line["msg"] == "request" && line["status"] == float64(http.StatusNotFound) {
			access = line
		}
	}
	require.Len(t, warnings, 1, "stdout: %s", stdout)
	assert.Equal(t, "final last_used_at write failed", warnings[0]["msg"])
	assert.Equal(t, float64(1), warnings[0]["lost"])
	assert.Equal(t, "stopped", lines[len(lines)-1]["msg"], "stopped must be the last line")
	require.NotNil(t, access, "no access line of the authenticated request")
	traceIDHex, isString := access["trace_id"].(string)
	require.True(t, isString, "the access line has no trace_id: %v", access)
	traceID, err := hex.DecodeString(traceIDHex)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(collector.received(), func(e export) bool { return bytes.Contains(e.body, traceID) }),
		"the collector did not get the span of trace %s", access["trace_id"])
}

func TestMigrateBringsAFreshDatabaseToTheLatestEmbeddedVersionAndARerunChangesNothing(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	schema, freshURL := freshSchema(t, pool, databaseURL)
	latest := testdb.LatestVersion(t)
	env := []string{"DATABASE_URL=" + freshURL}

	for _, run := range []string{"first run", "second run"} {
		// An empty work dir: the migrations must come from the binary, not from disk.
		p := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "migrate")
		stdout, stderr, exitCode := p.Wait(testbin.Bound)

		require.Equal(t, 0, exitCode, "%s: stderr: %s", run, stderr)
		assert.Empty(t, stderr, run)
		line := testbin.OneJSONLine(t, stdout)
		assert.Equal(t, "info", line["level"], run)
		assert.Equal(t, float64(latest), line["version"], "%s: logged version", run)
		var version int64
		var isDirty bool
		require.NoError(t, pool.QueryRow(t.Context(), "SELECT version, dirty FROM "+schema+".schema_migrations").Scan(&version, &isDirty), run)
		assert.Equal(t, int64(latest), version, "%s: applied version", run)
		assert.False(t, isDirty, "%s: the version is dirty", run)
	}
}

func TestMigrateExitsOneWithOneJSONErrorLineAndNoPasswordWhenPostgresIsUnreachable(t *testing.T) {
	password := "pw-" + rand.Text()

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), []string{"DATABASE_URL=" + closedDatabaseURL(t, password)}, "migrate")
	stdout, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout)
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
	assert.NotContains(t, stderr, password)
}

// withDatabase returns env with a DATABASE_URL added. Nothing listens at that URL: the api does not
// connect at startup, so the tests that need no database still pass the required variable.
func withDatabase(t *testing.T, env ...string) []string {
	t.Helper()
	return append(env, "DATABASE_URL="+closedDatabaseURL(t, "gofloat"))
}

// freeMetricsPort returns a METRICS_PORT variable on a free port, so binaries running at once never
// share the 9464 default.
func freeMetricsPort(t *testing.T) string {
	t.Helper()
	return "METRICS_PORT=" + strconv.Itoa(testbin.FreePort(t))
}

// export is one request a collector got.
type export struct {
	method string
	path   string
	body   []byte
}

// collector is a fake OTLP/HTTP collector that records every request and answers 200.
type collector struct {
	url     string
	mu      sync.Mutex
	exports []export
}

func newCollector(t *testing.T) *collector {
	t.Helper()
	c := &collector{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.exports = append(c.exports, export{method: r.Method, path: r.URL.Path, body: body})
	}))
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

func (c *collector) received() []export {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exports
}

// hangingCollector returns the URL of a collector that accepts connections and never answers.
func hangingCollector(t *testing.T) string {
	t.Helper()
	released := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-released:
		}
	}))
	t.Cleanup(srv.Close)
	// Cleanups run last-registered first, so the handlers return before Close waits for them.
	t.Cleanup(func() { close(released) })
	return srv.URL
}

// closedDatabaseURL returns a postgres:// URL with password on a loopback port where nothing listens.
func closedDatabaseURL(t *testing.T, password string) string {
	t.Helper()
	return "postgres://gofloat:" + password + "@127.0.0.1:" + strconv.Itoa(testbin.FreePort(t)) + "/gofloat?sslmode=disable"
}

// freshSchema creates an empty schema, with no migration applied, next to the helper's one. It
// returns its name and databaseURL with the search_path set to it. The schema is dropped at the end.
func freshSchema(t *testing.T, pool *pgxpool.Pool, databaseURL string) (string, string) {
	t.Helper()
	schema := "fresh_" + strings.ToLower(rand.Text())
	_, err := pool.Exec(t.Context(), "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	// The pool closes in an earlier-registered cleanup, which runs after this one.
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		assert.NoError(t, err)
	})
	u, err := url.Parse(databaseURL)
	require.NoError(t, err)
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	return schema, u.String()
}

// get returns the status and the body of GET path on the api at port.
func get(t *testing.T, port int, path string) (status int, body string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testbin.Bound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(content)
}

// reply is what the api answered to one request.
type reply struct {
	status int
	header http.Header
	body   string
}

// send sends GET path to the api at port, with key in X-API-Key unless key is empty. It returns an
// error instead of failing the test, so it can run inside require.Eventually.
func send(ctx context.Context, port int, path, key string) (reply, error) {
	ctx, cancel := context.WithTimeout(ctx, testbin.Bound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
	if err != nil {
		return reply{}, err
	}
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: string(content)}, err
}

// getWithKey is send that fails the test on a transport error.
func getWithKey(t *testing.T, port int, path, key string) reply {
	t.Helper()
	got, err := send(t.Context(), port, path, key)
	require.NoError(t, err)
	return got
}

// withWrongChecksum changes the last character of key, which belongs to its checksum.
func withWrongChecksum(key string) string {
	last := "0"
	if strings.HasSuffix(key, "0") {
		last = "1"
	}
	return key[:len(key)-1] + last
}

// problemCode returns the code of a problem body.
func problemCode(t *testing.T, body string) string {
	t.Helper()
	var problem struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &problem), "body is not a problem: %s", body)
	return problem.Code
}

// issueAdminKey creates an admin client on databaseURL and returns a live key issued to it.
func issueAdminKey(t *testing.T, databaseURL string) string {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), databaseURL)
	require.NoError(t, err)
	defer pool.Close()
	createClient(t, pool, "final-write")
	key, _, err := service.NewAPIAccess(repository.NewAPIAccessRepository(pool)).CreateKey(t.Context(),
		service.NewKey{ClientName: "final-write", Env: "live"})
	require.NoError(t, err)
	return key
}

// scrape returns the status, the content type and the body of GET /metrics at port.
func scrape(t *testing.T, port int) (status int, contentType, body string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testbin.Bound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/metrics", nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	content, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(content)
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
