//go:build integration

package cmd_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/testbin"
	"github.com/mayckol/gofloat/internal/testdb"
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
			stdout, stderr, exitCode := testbin.RunBinary(t, bin.pkg, t.TempDir(), withDatabase(t, "LOG_LEVEL=loud"))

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
			p := testbin.StartBinary(t, bin.pkg, workDir, withDatabase(t, "HTTP_PORT="+strconv.Itoa(port)))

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
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), withDatabase(t, "HTTP_PORT="+strconv.Itoa(port), "SHUTDOWN_DRAIN_DELAY=1m"))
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

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), withDatabase(t, "HTTP_PORT="+port))
	_, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
	assert.Contains(t, line["error"], "address already in use")
}

func TestHealthcheckExitsZeroWhileTheAPIIsLive(t *testing.T) {
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)))
	api := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	api.WaitForLog("starting", testbin.Bound)

	check := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "healthcheck")
	stdout, stderr, exitCode := check.Wait(testbin.Bound)

	assert.Equal(t, 0, exitCode)
	assert.Empty(t, stdout, "the healthcheck must not start a server")
	assert.Empty(t, stderr)
}

func TestHealthcheckExitsOneWithOneJSONErrorLineWhenNothingListens(t *testing.T) {
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)))

	check := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "healthcheck")
	stdout, stderr, exitCode := check.Wait(3 * time.Second)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "the healthcheck must not start a server")
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
}

func TestAnUnknownArgumentExitsOneWithOneJSONLineNamingEveryCommand(t *testing.T) {
	env := withDatabase(t, "HTTP_PORT="+strconv.Itoa(testbin.FreePort(t)))

	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env, "bogus")
	stdout, stderr, exitCode := p.Wait(testbin.Bound)

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "no server may start")
	line := testbin.OneJSONLine(t, stderr)
	assert.Contains(t, line["error"], "healthcheck")
	assert.Contains(t, line["error"], "migrate")
}

func TestReadyzAnswersReadyWhilePostgresAnswers(t *testing.T) {
	_, databaseURL := testdb.New(t)
	port := testbin.FreePort(t)
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), []string{"HTTP_PORT=" + strconv.Itoa(port), "DATABASE_URL=" + databaseURL})
	p.WaitForLog("starting", testbin.Bound)

	status, body := get(t, port, "/readyz")

	assert.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"status":"ready"}`, body)
}

// The api must start, stay alive and name the failing check while Postgres is down, and the
// warning it logs must not carry the password of DATABASE_URL.
func TestAPIStartsWhilePostgresIsDownAndReadyzNamesItWithoutLeakingThePassword(t *testing.T) {
	password := "pw-" + rand.Text()
	port := testbin.FreePort(t)
	env := []string{"HTTP_PORT=" + strconv.Itoa(port), "DATABASE_URL=" + closedDatabaseURL(t, password)}
	p := testbin.StartBinary(t, apiPkg, t.TempDir(), env)
	p.WaitForLog("starting", testbin.Bound)

	livezStatus, _ := getLivez(t, port)
	asked := time.Now()
	status, body := get(t, port, "/readyz")
	took := time.Since(asked)
	warning := p.WaitForLog("readiness check failed", testbin.Bound)
	p.Signal(syscall.SIGTERM)
	stdout, stderr, _ := p.Wait(testbin.Bound)

	assert.Equal(t, http.StatusOK, livezStatus, "/livez must not depend on the database")
	assert.Equal(t, http.StatusServiceUnavailable, status, "/readyz body: %s", body)
	var problem map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &problem), "/readyz body: %s", body)
	assert.Equal(t, "server.not_ready", problem["code"])
	assert.Equal(t, "Not ready: postgres.", problem["detail"])
	assert.Less(t, took, 3*time.Second, "/readyz must answer within its 2 s window")
	assert.Equal(t, "postgres", warning["check"])
	assert.NotContains(t, stdout, password)
	assert.NotContains(t, stderr, password)
}

func TestMigrateBringsAFreshDatabaseToTheLatestEmbeddedVersionAndARerunChangesNothing(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	schema, freshURL := freshSchema(t, pool, databaseURL)
	latest := latestEmbeddedVersion(t)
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

// latestEmbeddedVersion reads the highest NNNNNN prefix of the up files built into the binary.
func latestEmbeddedVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(database.Migrations, "*.up.sql")
	require.NoError(t, err)
	require.NotEmpty(t, names, "no migration is embedded")
	var latest uint
	for _, name := range names {
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseUint(prefix, 10, 64)
		require.NoError(t, err, "migration %s has no numeric prefix", name)
		latest = max(latest, uint(version))
	}
	return latest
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
