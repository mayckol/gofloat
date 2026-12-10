//go:build integration

package grafana

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/messaging"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/internal/testkafka"
)

func TestEveryMetricTheEventsDashboardQueriesIsInARealWorkerScrape(t *testing.T) {
	raw, err := os.ReadFile("dashboards/events.json")
	require.NoError(t, err)
	var d dashboard
	require.NoError(t, json.Unmarshal(raw, &d))
	assert.Equal(t, "events", d.UID)

	pool, _ := testdb.New(t)
	kafka := testkafka.New(t)
	client, err := kgo.NewClient(kgo.SeedBrokers(kafka.Brokers...))
	require.NoError(t, err)
	t.Cleanup(client.Close)
	require.NoError(t, messaging.EnsureTopics(t.Context(), client, 1))
	admin := kadm.NewClient(client)
	// The audit consumer, as the worker runs it, so the group is a live consumer group.
	consumerClient, err := kgo.NewClient(append(messaging.ConsumerOptions(), kgo.SeedBrokers(kafka.Brokers...))...)
	require.NoError(t, err)
	consumer := messaging.NewConsumer(consumerClient, repository.NewAuditRepository(pool), noop.NewTracerProvider(), time.Now)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumer.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		assert.NoError(t, <-done)
		consumerClient.Close()
	})
	require.Eventually(t, func() bool {
		groups, err := admin.Lag(t.Context(), messaging.AuditGroup)
		return err == nil && groups.Error() == nil && groups[messaging.AuditGroup].State == "Stable"
	}, 60*time.Second, 200*time.Millisecond, "the audit consumer never joined its group")

	tel, err := telemetry.Setup("worker", "", zap.NewNop())
	require.NoError(t, err)
	require.NoError(t, messaging.RegisterLagMetrics(tel.MeterProvider().Meter("test"),
		repository.NewOutboxRepository(pool), admin, time.Now))
	rec := httptest.NewRecorder()
	tel.MetricsHandler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	scraped := scrapedNames(rec.Body.String())

	var titles []string
	for _, p := range d.Panels {
		titles = append(titles, p.Title)
		assert.Equal(t, datasource{Type: "prometheus", UID: prometheusUID}, p.Datasource, "panel %q", p.Title)
		require.NotEmpty(t, p.Targets, "panel %q has no query", p.Title)
		for _, tg := range p.Targets {
			names := queriedNames(tg)
			require.NotEmpty(t, names, "no metric found in query %q of panel %q", tg.Expr, p.Title)
			for _, name := range names {
				assert.True(t, scraped[name], "panel %q queries %q, which the worker does not export", p.Title, name)
			}
		}
	}
	assert.Equal(t, []string{"Outbox lag", "Oldest unpublished event", "Consumer lag",
		"Oldest published event missing from the audit"}, titles)

	alerts, err := os.ReadFile("../prometheus/alerts.yml")
	require.NoError(t, err)
	for _, line := range strings.Split(string(alerts), "\n") {
		if expr, found := strings.CutPrefix(strings.TrimSpace(line), "expr: gofloat_"); found {
			name, _, _ := strings.Cut("gofloat_"+expr, " ")
			assert.True(t, scraped[name], "alerts.yml uses %q, which the worker does not export", name)
		}
	}
}
