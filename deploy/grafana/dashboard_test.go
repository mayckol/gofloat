package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
)

// prometheusUID is the uid of the Prometheus datasource that provisioning/datasources gives Grafana.
const prometheusUID = "prometheus"

type datasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type target struct {
	Datasource   datasource `json:"datasource"`
	Expr         string     `json:"expr"`
	LegendFormat string     `json:"legendFormat"`
}

type panel struct {
	Title      string     `json:"title"`
	Datasource datasource `json:"datasource"`
	Targets    []target   `json:"targets"`
}

type dashboard struct {
	UID    string  `json:"uid"`
	Title  string  `json:"title"`
	Panels []panel `json:"panels"`
}

func loadAPIOverview(t *testing.T) dashboard {
	t.Helper()
	raw, err := os.ReadFile("dashboards/api-overview.json")
	require.NoError(t, err)
	var d dashboard
	require.NoError(t, json.Unmarshal(raw, &d))
	return d
}

func TestTheAPIOverviewDashboardHasItsPanelsOnTheProvisionedPrometheus(t *testing.T) {
	d := loadAPIOverview(t)

	assert.Equal(t, "api-overview", d.UID)
	assert.Equal(t, "API overview", d.Title)
	var titles []string
	for _, p := range d.Panels {
		titles = append(titles, p.Title)
		assert.Equal(t, datasource{Type: "prometheus", UID: prometheusUID}, p.Datasource, "panel %q", p.Title)
		require.NotEmpty(t, p.Targets, "panel %q has no query", p.Title)
		for _, tg := range p.Targets {
			assert.Equal(t, datasource{Type: "prometheus", UID: prometheusUID}, tg.Datasource, "query %q of panel %q", tg.Expr, p.Title)
		}
	}
	assert.Equal(t, []string{
		"Requests since start",
		"Request rate by route",
		"Error rate by route",
		"Latency p50 / p95 / p99 by route",
		"Rejections by reason",
	}, titles)
}

// A single request must show: a rate over a window that holds one request rounds to nothing.
func TestRequestsSinceStartIsTheRawCountOfEveryRequest(t *testing.T) {
	for _, p := range loadAPIOverview(t).Panels {
		if p.Title != "Requests since start" {
			continue
		}
		require.Len(t, p.Targets, 1)
		assert.Equal(t, "sum(http_server_request_duration_seconds_count)", p.Targets[0].Expr)
		return
	}
	require.Fail(t, `no "Requests since start" panel`)
}

func TestEveryMetricAndLabelTheAPIOverviewQueriesIsInARealScrape(t *testing.T) {
	scraped := scrapedNames(scrapeAfterOneOfEachAnswer(t))

	for _, p := range loadAPIOverview(t).Panels {
		for _, tg := range p.Targets {
			names := queriedNames(tg)
			require.NotEmpty(t, names, "no metric found in query %q of panel %q", tg.Expr, p.Title)
			for _, name := range names {
				assert.True(t, scraped[name], "panel %q queries %q, which the api does not export; query %q", p.Title, name, tg.Expr)
			}
		}
	}
}

// promqlWords are the functions and keywords the dashboard's queries use: every other word of a
// query is a metric or a label name.
var promqlWords = map[string]bool{
	"sum": true, "avg": true, "max": true, "min": true, "count": true, "by": true, "without": true,
	"rate": true, "irate": true, "increase": true, "histogram_quantile": true, "on": true, "ignoring": true,
}

var (
	stringLiterals = regexp.MustCompile(`"[^"]*"`)
	rangeWindows   = regexp.MustCompile(`\[[^\]]*\]`)
	grafanaVars    = regexp.MustCompile(`\$\w+`)
	identifiers    = regexp.MustCompile(`[a-zA-Z_:][a-zA-Z0-9_:]*`)
	legendLabels   = regexp.MustCompile(`\{\{\s*(\w+)\s*\}\}`)
)

// queriedNames returns the metric and label names of a query and of its legend, without label
// values, range windows and Grafana variables.
func queriedNames(tg target) []string {
	expr := stringLiterals.ReplaceAllString(tg.Expr, "")
	expr = rangeWindows.ReplaceAllString(expr, "")
	expr = grafanaVars.ReplaceAllString(expr, "")
	var names []string
	for _, word := range identifiers.FindAllString(expr, -1) {
		if !promqlWords[word] {
			names = append(names, word)
		}
	}
	for _, m := range legendLabels.FindAllStringSubmatch(tg.LegendFormat, -1) {
		names = append(names, m[1])
	}
	return names
}

var (
	sampleLine = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?\s`)
	labelNames = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="`)
)

// scrapedNames returns every metric and label name of the samples in a Prometheus text scrape.
func scrapedNames(body string) map[string]bool {
	names := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		m := sampleLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		names[m[1]] = true
		for _, label := range labelNames.FindAllStringSubmatch(m[2], -1) {
			names[label[1]] = true
		}
	}
	return names
}

// scrapeAfterOneOfEachAnswer serves one 200, one load-shed 503 and one timeout 503 through the real
// router on the meter provider the api runs with, and returns the scrape Prometheus would get.
func scrapeAfterOneOfEachAnswer(t *testing.T) string {
	t.Helper()
	tel, err := telemetry.Setup("api", "", zap.NewNop())
	require.NoError(t, err)
	started, release := make(chan struct{}), make(chan struct{})
	srv := webserver.New(webserver.Options{
		Routes: func(r chi.Router) {
			r.Get("/block", func(w http.ResponseWriter, _ *http.Request) {
				close(started)
				<-release
				w.WriteHeader(http.StatusOK)
			})
			r.Get("/wait", handlers.Handle(func(_ http.ResponseWriter, r *http.Request) error {
				<-r.Context().Done()
				return r.Context().Err()
			}))
		},
		Authenticator:  webservertest.AdminAuthenticator{},
		MaxInFlight:    1,
		RequestTimeout: 10 * time.Millisecond,
		MeterProvider:  tel.MeterProvider(),
		TracerProvider: tel.TracerProvider(),
	})

	blocked := make(chan int)
	go func() { blocked <- serve(srv, "/api/v1/block") }()
	waitFor(t, started, "the request that fills the load shed")
	require.Equal(t, http.StatusServiceUnavailable, serve(srv, "/api/v1/wait"), "load-shed request")
	close(release)
	require.Equal(t, http.StatusOK, <-blocked, "held request")
	require.Equal(t, http.StatusServiceUnavailable, serve(srv, "/api/v1/wait"), "timed-out request")

	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	return rec.Body.String()
}

func serve(srv *webserver.Server, path string) int {
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	return rec.Code
}

// waitFor waits for an event; the bound only keeps a broken test from hanging.
func waitFor(t *testing.T, event <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for "+what)
	}
}
