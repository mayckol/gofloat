package nginx

import (
	"net/netip"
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

// A re-resolve can drop a stopped replica while its connect is pending; nginx then has one peer left
// and does not retry the timed-out connect on it, so the client gets a 504.
func TestUpstreamIsResolvedOnlyAtStartup(t *testing.T) {
	ds := loadDirectives(t)
	assert.Empty(t, named(ds, "resolver"), "no resolver: the upstream must keep both replicas")

	servers := named(upstreamDirectives(t), "server")
	require.NotEmpty(t, servers, "no upstream server")
	for _, server := range servers {
		assert.NotContains(t, server.Args, "resolve", "server %v must not re-resolve its name", server.Args)
	}
}

// nginx keeps the address it resolved at startup, so a restarted replica must come back on it, and a
// container with no fixed address (nginx) must never be given a replica's.
func TestEveryUpstreamReplicaHasAFixedAddressOutsideTheDynamicRange(t *testing.T) {
	compose := loadCompose(t)
	ipam := compose.Networks["default"].IPAM.Config
	require.Len(t, ipam, 1, "the default network must set one subnet")
	subnet, err := netip.ParsePrefix(ipam[0].Subnet)
	require.NoError(t, err, "subnet")
	dynamic, err := netip.ParsePrefix(ipam[0].IPRange)
	require.NoError(t, err, "ip_range")

	servers := named(upstreamDirectives(t), "server")
	require.NotEmpty(t, servers, "no upstream server")
	for _, server := range servers {
		host, _, _ := strings.Cut(server.Args[0], ":")
		service, found := compose.Services[host]
		require.True(t, found, "upstream server %s is not a compose service", host)

		addr, err := netip.ParseAddr(service.Networks["default"].IPv4Address)
		require.NoError(t, err, "%s must set a fixed ipv4_address on the default network", host)
		assert.True(t, subnet.Contains(addr), "%s address %s must be in the subnet %s", host, addr, subnet)
		assert.False(t, dynamic.Contains(addr), "%s address %s must be outside ip_range %s", host, addr, dynamic)
	}
}

// Docker must not kill a replica that is still waiting or draining.
func TestDrainDelayFitsTheStopGracePeriod(t *testing.T) {
	delay := parseDuration(t, composeDrainDelay(t))

	for name, service := range apiServices(t) {
		grace := parseDuration(t, service.StopGracePeriod)
		assert.LessOrEqual(t, delay+lifecycle.DefaultDeadlines.Drain, grace, "%s: stop_grace_period must cover the drain delay and the drain", name)
	}
}
