package nginx

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/lifecycle"
)

// parseDuration reads an nginx time like 20s, 500ms or 1m. A bare number is seconds, as in nginx.
func parseDuration(t *testing.T, s string) time.Duration {
	t.Helper()
	if _, err := strconv.Atoi(s); err == nil {
		s += "s"
	}
	d, err := time.ParseDuration(s)
	require.NoError(t, err, "cannot read the time %q", s)
	return d
}

// durations returns the value of every directive called name, which must be set: nginx's own default is 60 s.
func durations(t *testing.T, name string) []time.Duration {
	t.Helper()
	ds := named(loadDirectives(t), name)
	require.NotEmpty(t, ds, "%s must be set", name)

	var values []time.Duration
	for _, d := range ds {
		require.Len(t, d.Args, 1, "%s %v", name, d.Args)
		values = append(values, parseDuration(t, d.Args[0]))
	}
	return values
}

// upstreamDirectives returns the directives inside any upstream block.
func upstreamDirectives(t *testing.T) []directive {
	t.Helper()
	var inside []directive
	for _, d := range loadDirectives(t) {
		if strings.HasPrefix(d.Block, "upstream ") {
			inside = append(inside, d)
		}
	}
	require.NotEmpty(t, inside, "no upstream block")
	return inside
}

func TestReadAndSendTimeoutsOutlastTheAPIsDrain(t *testing.T) {
	apiStops := lifecycle.DefaultDeadlines.Drain + lifecycle.DefaultDeadlines.Grace
	for _, name := range []string{"proxy_read_timeout", "proxy_send_timeout"} {
		for _, got := range durations(t, name) {
			assert.GreaterOrEqual(t, got, 20*time.Second, "%s", name)
			assert.Greater(t, got, apiStops, "%s must outlast the API's drain and grace, or nginx answers 504 before server.shutting_down", name)
		}
	}
}

func TestConnectTimeoutIsOneSecondAtMost(t *testing.T) {
	for _, got := range durations(t, "proxy_connect_timeout") {
		assert.LessOrEqual(t, got, time.Second, "a retry after a vanished replica must not wait longer")
	}
}

func TestErrorInterceptionStaysOff(t *testing.T) {
	for _, d := range named(loadDirectives(t), "proxy_intercept_errors") {
		assert.Equal(t, []string{"off"}, d.Args, "an API 503 must reach the client with its own body")
	}
}

func TestRetriesOnlyOnErrorAndTimeout(t *testing.T) {
	ds := named(loadDirectives(t), "proxy_next_upstream")
	require.NotEmpty(t, ds, "proxy_next_upstream must be set: nginx's default is error timeout, but the rule must be written down")

	for _, d := range ds {
		assert.ElementsMatch(t, []string{"error", "timeout"}, d.Args, "never http_5xx (503s are not retried) or non_idempotent (a POST could run twice)")
	}
}

func TestUpstreamHasNoKeepalive(t *testing.T) {
	for _, d := range upstreamDirectives(t) {
		assert.NotContains(t, d.Name, "keepalive", "a kept-alive connection to a stopped replica fails a POST with 502")
	}
}

// resolverValids returns the valid time of every resolver, which must set one.
func resolverValids(t *testing.T) []time.Duration {
	t.Helper()
	var valids []time.Duration
	for _, d := range named(loadDirectives(t), "resolver") {
		valid, ok := d.param("valid")
		require.True(t, ok, "resolver %v must set valid", d.Args)
		valids = append(valids, parseDuration(t, valid))
	}
	require.NotEmpty(t, valids, "no resolver")
	return valids
}

// failTimeouts maps each upstream server to its fail_timeout.
func failTimeouts(t *testing.T) map[string]time.Duration {
	t.Helper()
	servers := named(upstreamDirectives(t), "server")
	require.NotEmpty(t, servers, "no upstream server")

	timeouts := map[string]time.Duration{}
	for _, server := range servers {
		failTimeout := 10 * time.Second // nginx's default
		if value, ok := server.param("fail_timeout"); ok {
			failTimeout = parseDuration(t, value)
		}
		timeouts[strings.Join(server.Args, " ")] = failTimeout
	}
	return timeouts
}

func TestResolverRefreshesBeforeAServerSkipEnds(t *testing.T) {
	for server, failTimeout := range failTimeouts(t) {
		for _, valid := range resolverValids(t) {
			assert.Less(t, valid, failTimeout, "server %s: a dropped replica must leave the upstream before its skip ends", server)
		}
	}
}

// The first refused connect during the drain delay starts the server's skip; nginx must drop the
// vanished address before that skip ends, and Docker must not kill a replica that is still draining.
func TestDrainDelayFitsTheResolverTheSkipAndTheStopGracePeriod(t *testing.T) {
	delay := parseDuration(t, composeDrainDelay(t))

	for _, valid := range resolverValids(t) {
		// Re-resolving during the delay changes nothing: Docker DNS returns the same address while the
		// replica runs, so nginx drops the name only at its first resolve after the exit.
		assert.Greater(t, delay, valid, "the drain delay must stay above the resolver's valid (the rule set for this stack), so a request is likely to hit the closed listener and mark the replica failed")
		for server, failTimeout := range failTimeouts(t) {
			// The skip can start right at SIGTERM; 1 s covers timer rounding and DNS latency.
			assert.LessOrEqual(t, delay+valid+time.Second, failTimeout, "server %s: drain delay %s + valid %s must leave at least 1s of fail_timeout", server, delay, valid)
		}
	}
	for name, service := range apiServices(t) {
		grace := parseDuration(t, service.StopGracePeriod)
		assert.LessOrEqual(t, delay+lifecycle.DefaultDeadlines.Drain, grace, "%s: stop_grace_period must cover the drain delay and the drain", name)
	}
}
