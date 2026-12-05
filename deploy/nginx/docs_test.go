package nginx

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readDecisions(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile("../../docs/decisions.md")
	require.NoError(t, err)
	return string(src)
}

// decisionRow returns the line of the table row whose first cell is name.
func decisionRow(t *testing.T, doc, name string) string {
	t.Helper()
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "| "+name+" |") {
			return line
		}
	}
	require.FailNow(t, "decisions.md has no table row", "row %q", name)
	return ""
}

// stableCodeStatuses maps each code of the stable-codes table to its status.
func stableCodeStatuses(t *testing.T, doc string) map[string]string {
	t.Helper()
	_, section, found := strings.Cut(doc, "**Stable error codes.**")
	require.True(t, found, "decisions.md has no stable error codes section")
	section, _, _ = strings.Cut(section, "\n### ")

	statuses := map[string]string{}
	for _, line := range strings.Split(section, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(line, "|")
		statuses[strings.Trim(strings.TrimSpace(cells[1]), "`")] = strings.TrimSpace(cells[2])
	}
	return statuses
}

// mentions reports whether text holds phrase as whole words, so "burst 4" is not found in "burst 40".
func mentions(text, phrase string) bool {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(phrase) + `\b`).MatchString(text)
}

// written returns a directive as it reads in the config, like "proxy_connect_timeout 1s".
func written(d directive) string {
	return d.Name + " " + strings.Join(d.Args, " ")
}

func TestStableCodesTableListsEveryCodeNginxWritesWithItsStatus(t *testing.T) {
	statuses := stableCodeStatuses(t, readDecisions(t))
	locations := errorPageLocations(t, loadDirectives(t))
	require.NotEmpty(t, locations)

	for status := range locations {
		code, ok := parseProblem(t, errorPageBody(t, status))["code"].(string)
		require.True(t, ok, "the body of the %d page has no code", status)

		got, listed := statuses[code]
		assert.True(t, listed, "code %s of the %d page is missing from the stable-codes table", code, status)
		assert.Equal(t, strconv.Itoa(status), got, "status of %s in the stable-codes table", code)
	}
}

func TestGlobalRateLimitRowStatesTheRateAndBurstOfEveryLimit(t *testing.T) {
	row := decisionRow(t, readDecisions(t), "Global rate limit")
	ds := loadDirectives(t)

	rates := map[string]string{}
	for _, zone := range named(ds, "limit_req_zone") {
		id, _ := zone.param("zone")
		name, _, _ := strings.Cut(id, ":")
		rates[name], _ = zone.param("rate")
	}
	limits := named(ds, "limit_req")
	require.NotEmpty(t, limits, "no limit_req in the config")

	for _, limit := range limits {
		name, _ := limit.param("zone")
		burst, _ := limit.param("burst")
		rate, ok := rates[name]
		require.True(t, ok, "limit_req %v names a zone with no limit_req_zone", limit.Args)

		want := strings.Replace(rate, "r/", " r/", 1) + ", burst " + burst
		assert.True(t, mentions(row, want), "the Global rate limit row must state %q for zone %s", want, name)
	}
}

func TestReplicaRemovalRowNamesTheRetryConditionsConnectTimeoutAndDrainDelay(t *testing.T) {
	row := decisionRow(t, readDecisions(t), "Removing a replica from rotation")
	ds := loadDirectives(t)

	for _, name := range []string{"proxy_next_upstream", "proxy_connect_timeout"} {
		rules := named(ds, name)
		require.NotEmpty(t, rules, "%s must be set", name)
		for _, rule := range rules {
			// The row writes each directive whole in backticks, so "proxy_next_upstream error" does not match "error timeout".
			assert.Contains(t, row, "`"+written(rule)+"`", "the Removing a replica from rotation row must name the directive")
		}
	}
	delay := "`SHUTDOWN_DRAIN_DELAY: " + composeDrainDelay(t) + "`"
	assert.Contains(t, row, delay, "the Removing a replica from rotation row must state the drain delay docker-compose.yml sets")
}
