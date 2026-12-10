//go:build integration

package messaging_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/messaging"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/internal/testkafka"
)

type eventsEnv struct {
	pool     *pgxpool.Pool
	kafka    *testkafka.Kafka
	producer *kgo.Client
	outbox   *repository.OutboxRepository
	audit    *repository.AuditRepository
	spans    *tracetest.SpanRecorder
	tracing  trace.TracerProvider
}

func newEventsEnv(t *testing.T) eventsEnv {
	t.Helper()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	pool, _ := testdb.New(t)
	kafka := testkafka.New(t)
	producer, err := kgo.NewClient(kgo.SeedBrokers(kafka.Brokers...))
	require.NoError(t, err)
	t.Cleanup(producer.Close)
	require.NoError(t, messaging.EnsureTopics(t.Context(), producer, 6))
	spans := tracetest.NewSpanRecorder()
	return eventsEnv{
		pool: pool, kafka: kafka, producer: producer, spans: spans,
		outbox: repository.NewOutboxRepository(pool), audit: repository.NewAuditRepository(pool),
		tracing: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
	}
}

// run starts fn until the test ends.
func run(t *testing.T, fn func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.NoError(t, fn(ctx))
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func (env eventsEnv) startRelay(t *testing.T) *messaging.Relay {
	t.Helper()
	relay := messaging.NewRelay(repository.NewRelayLock(env.pool), env.outbox, env.producer, env.tracing, time.Now)
	relay.Idle = 50 * time.Millisecond
	run(t, relay.Run)
	return relay
}

func (env eventsEnv) startConsumer(t *testing.T, audit database.AuditStore) {
	t.Helper()
	client, err := kgo.NewClient(append(messaging.ConsumerOptions(), kgo.SeedBrokers(env.kafka.Brokers...),
		kgo.FetchMaxWait(200*time.Millisecond))...)
	require.NoError(t, err)
	consumer := messaging.NewConsumer(client, audit, env.tracing, time.Now)
	consumer.RetryMin, consumer.RetryMax = 20*time.Millisecond, 100*time.Millisecond
	run(t, consumer.Run)
	t.Cleanup(client.Close) // registered after run's stop, so it closes once Run returned
}

func (env eventsEnv) queue(t *testing.T, ctx context.Context, cargo uuid.UUID, from, to entity.CargoStatus) entity.StatusEvent {
	t.Helper()
	event := entity.StatusEvent{
		EventID: uuid.Must(uuid.NewV7()), CargoID: cargo, OldStatus: from, NewStatus: to,
		OccurredAt: time.Now().UTC().Truncate(time.Microsecond),
	}
	require.NoError(t, env.outbox.Insert(ctx, event))
	return event
}

func (env eventsEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, env.pool.QueryRow(t.Context(), query, args...).Scan(&n))
	return n
}

func (env eventsEnv) waitForAudit(t *testing.T, want int) {
	t.Helper()
	require.Eventually(t, func() bool { return env.count(t, "SELECT count(*) FROM cargo_events") >= want },
		30*time.Second, 50*time.Millisecond, "the audit never reached %d rows", want)
	time.Sleep(300 * time.Millisecond) // a late duplicate would land now
	assert.Equal(t, want, env.count(t, "SELECT count(*) FROM cargo_events"), "one audit row per event")
}

func TestAStatusEventTravelsToTheAuditInOneTrace(t *testing.T) {
	env := newEventsEnv(t)
	env.startRelay(t)
	env.startConsumer(t, env.audit)
	requestCtx, request := env.tracing.Tracer("test").Start(t.Context(), "PATCH /api/v1/cargoes/{id}/status")
	event := env.queue(t, requestCtx, uuid.New(), entity.CargoStatusPending, entity.CargoStatusInTransit)
	request.End()

	env.waitForAudit(t, 1)
	var stored entity.StatusEvent
	require.NoError(t, env.pool.QueryRow(t.Context(),
		"SELECT event_id, cargo_id, old_status, new_status, occurred_at FROM cargo_events").
		Scan(&stored.EventID, &stored.CargoID, &stored.OldStatus, &stored.NewStatus, &stored.OccurredAt))
	stored.OccurredAt = stored.OccurredAt.UTC()
	assert.Equal(t, event, stored)
	assert.Equal(t, 0, env.count(t, "SELECT count(*) FROM outbox WHERE published_at IS NULL"))

	byName := map[string]sdktrace.ReadOnlySpan{}
	require.Eventually(t, func() bool {
		for _, span := range env.spans.Ended() {
			byName[span.Name()] = span
		}
		return byName["cargo.status_changed process"] != nil
	}, 5*time.Second, 50*time.Millisecond)
	publish, process := byName["cargo.status_changed publish"], byName["cargo.status_changed process"]
	require.NotNil(t, publish)
	traceID := request.SpanContext().TraceID()
	assert.Equal(t, traceID, publish.SpanContext().TraceID(), "the publish continues the request's trace")
	assert.Equal(t, request.SpanContext().SpanID(), publish.Parent().SpanID())
	assert.Equal(t, traceID, process.SpanContext().TraceID(), "the consumer continues it through the Kafka headers")
	assert.Equal(t, publish.SpanContext().SpanID(), process.Parent().SpanID())
	assert.Equal(t, trace.SpanKindProducer, publish.SpanKind())
	assert.Equal(t, trace.SpanKindConsumer, process.SpanKind())
}

func TestAnEventQueuedWhileKafkaIsDownIsAuditedOnceItReturns(t *testing.T) {
	env := newEventsEnv(t)
	env.startRelay(t)
	env.startConsumer(t, env.audit)
	env.kafka.Stop(t)

	env.queue(t, t.Context(), uuid.New(), entity.CargoStatusPending, entity.CargoStatusInTransit)
	time.Sleep(2 * time.Second)
	assert.Equal(t, 1, env.count(t, "SELECT count(*) FROM outbox WHERE published_at IS NULL"), "nothing is marked while Kafka is down")
	env.kafka.Start(t)

	env.waitForAudit(t, 1)
	assert.Equal(t, 0, env.count(t, "SELECT count(*) FROM outbox WHERE published_at IS NULL"))
}

// markFailsOnce loses the first mark, as a relay that crashed after Kafka's acknowledgement would.
type markFailsOnce struct {
	database.OutboxQueue
	failed atomic.Bool
}

func (m *markFailsOnce) MarkPublished(ctx context.Context, ids []int64, at time.Time) error {
	if m.failed.CompareAndSwap(false, true) {
		return errors.New("relay stopped before marking")
	}
	return m.OutboxQueue.MarkPublished(ctx, ids, at)
}

func TestAnEventPublishedTwiceIsAuditedOnce(t *testing.T) {
	env := newEventsEnv(t)
	env.queue(t, t.Context(), uuid.New(), entity.CargoStatusPending, entity.CargoStatusInTransit)
	relay := messaging.NewRelay(repository.NewRelayLock(env.pool), &markFailsOnce{OutboxQueue: env.outbox}, env.producer, env.tracing, time.Now)
	t.Cleanup(func() { assert.NoError(t, relay.Run(canceled()), "gives the lock back") })

	_, err := relay.Publish(t.Context())
	require.Error(t, err, "the first round loses its mark")
	marked, err := relay.Publish(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, marked, "the event is published again")
	env.startConsumer(t, env.audit)

	env.waitForAudit(t, 1)
	offsets, err := kadm.NewClient(env.producer).ListEndOffsets(t.Context(), messaging.TopicStatusChanged)
	require.NoError(t, err)
	var records int64
	offsets.Each(func(o kadm.ListedOffset) { records += o.Offset })
	assert.EqualValues(t, 2, records, "Kafka holds both copies; the audit keeps one")
}

func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestTwoConsumersKeepEachCargosOrder(t *testing.T) {
	env := newEventsEnv(t)
	env.startConsumer(t, env.audit)
	env.startConsumer(t, env.audit)
	env.startRelay(t)
	var want int
	cargoes := make([]uuid.UUID, 8)
	for i := range cargoes {
		cargoes[i] = uuid.New()
	}
	for _, step := range [][2]entity.CargoStatus{
		{entity.CargoStatusPending, entity.CargoStatusInTransit},
		{entity.CargoStatusInTransit, entity.CargoStatusDelivered},
	} {
		for _, cargo := range cargoes {
			env.queue(t, t.Context(), cargo, step[0], step[1])
			want++
		}
	}

	env.waitForAudit(t, want)
	for _, cargo := range cargoes {
		var inOrder bool
		require.NoError(t, env.pool.QueryRow(t.Context(), `
			SELECT bool_and(received_at >= prev) FROM (
				SELECT received_at, lag(received_at, 1, '-infinity') OVER (ORDER BY occurred_at) AS prev
				FROM cargo_events WHERE cargo_id = $1) e`, cargo).Scan(&inOrder))
		assert.True(t, inOrder, "cargo %s: delivered was stored before in_transit", cargo)
	}
}

func TestAnUnreadableMessageGoesToTheDeadLetterTopic(t *testing.T) {
	env := newEventsEnv(t)
	bad := &kgo.Record{Topic: messaging.TopicStatusChanged, Key: []byte("not-a-cargo"), Value: []byte(`{"new_status":"lost"}`)}
	require.NoError(t, env.producer.ProduceSync(t.Context(), bad).FirstErr())
	env.startConsumer(t, env.audit)
	env.startRelay(t)
	env.queue(t, t.Context(), uuid.New(), entity.CargoStatusPending, entity.CargoStatusCancelled)

	env.waitForAudit(t, 1)
	reader, err := kgo.NewClient(kgo.SeedBrokers(env.kafka.Brokers...), kgo.ConsumeTopics(messaging.TopicStatusChangedDLQ),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	require.NoError(t, err)
	t.Cleanup(reader.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	fetches := reader.PollRecords(ctx, 10)
	require.NoError(t, fetches.Err())
	records := fetches.Records()
	require.Len(t, records, 1)
	assert.Equal(t, bad.Value, records[0].Value, "the message is kept as it came")
	assert.Equal(t, bad.Key, records[0].Key)
}

// auditFailsTwice fails its first two inserts, as a database that is briefly down would.
type auditFailsTwice struct {
	database.AuditStore
	calls atomic.Int32
}

func (a *auditFailsTwice) Insert(ctx context.Context, e entity.StatusEvent, at time.Time) (bool, error) {
	if a.calls.Add(1) <= 2 {
		return false, errors.New("database unavailable")
	}
	return a.AuditStore.Insert(ctx, e, at)
}

func TestADatabaseErrorIsRetriedWithoutLosingTheEvent(t *testing.T) {
	env := newEventsEnv(t)
	flaky := &auditFailsTwice{AuditStore: env.audit}
	env.startConsumer(t, flaky)
	env.startRelay(t)
	env.queue(t, t.Context(), uuid.New(), entity.CargoStatusPending, entity.CargoStatusInTransit)

	env.waitForAudit(t, 1)
	assert.EqualValues(t, 3, flaky.calls.Load())
}

func TestOnlyOneRelayHoldsTheLockUntilItsConnectionDrops(t *testing.T) {
	pool, _ := testdb.New(t)
	first, second := repository.NewRelayLock(pool), repository.NewRelayLock(pool)
	t.Cleanup(func() {
		first.Release(context.Background())
		second.Release(context.Background())
	})

	held, err := first.Acquire(t.Context())
	require.NoError(t, err)
	require.True(t, held)
	held, err = second.Acquire(t.Context())
	require.NoError(t, err)
	assert.False(t, held, "a standby waits while the relay holds the lock")

	_, err = pool.Exec(t.Context(), `SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted`)
	require.NoError(t, err)
	assert.False(t, first.Held(t.Context()), "the relay notices its connection is gone")
	require.Eventually(t, func() bool {
		held, err := second.Acquire(t.Context())
		return err == nil && held
	}, 5*time.Second, 50*time.Millisecond, "the standby takes over")
	held, err = first.Acquire(t.Context())
	require.NoError(t, err)
	assert.False(t, held, "the old relay reconnects as the standby")
}

// The recovery exercise of docs/decisions.md: the audit group's offset expired, so events Kafka no
// longer holds are copied from the outbox. Cleanup keeps every row recovery may need.
func TestCleanupKeepsTheRecoveryCopyAndBackfillRestoresTheAudit(t *testing.T) {
	pool, _ := testdb.New(t)
	outbox, audit := repository.NewOutboxRepository(pool), repository.NewAuditRepository(pool)
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	rows := map[string]entity.StatusEvent{}
	for _, name := range []string{"unpublished", "young audited", "old unaudited", "old audited"} {
		event := entity.StatusEvent{
			EventID: uuid.Must(uuid.NewV7()), CargoID: uuid.New(), OldStatus: entity.CargoStatusPending,
			NewStatus: entity.CargoStatusInTransit, OccurredAt: now.Add(-9 * 24 * time.Hour),
		}
		require.NoError(t, outbox.Insert(t.Context(), event))
		rows[name] = event
	}
	publish := func(name string, at time.Time) {
		_, err := pool.Exec(t.Context(), "UPDATE outbox SET published_at = $1 WHERE event_id = $2", at, rows[name].EventID)
		require.NoError(t, err)
	}
	publish("young audited", now.Add(-time.Hour))
	publish("old unaudited", now.Add(-8*24*time.Hour))
	publish("old audited", now.Add(-8*24*time.Hour))
	for _, name := range []string{"young audited", "old audited"} {
		_, err := audit.Insert(t.Context(), rows[name], now)
		require.NoError(t, err)
	}
	left := func() []string {
		var names []string
		for name, event := range rows {
			var n int
			require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM outbox WHERE event_id = $1", event.EventID).Scan(&n))
			if n == 1 {
				names = append(names, name)
			}
		}
		return names
	}
	clean := func() {
		t.Helper()
		for {
			deleted, err := outbox.DeleteAudited(t.Context(), now.Add(-7*24*time.Hour), 500)
			require.NoError(t, err)
			if deleted == 0 {
				return
			}
		}
	}

	clean()
	assert.ElementsMatch(t, []string{"unpublished", "young audited", "old unaudited"}, left())

	var through int64
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT max(id) FROM outbox").Scan(&through))
	added, err := messaging.Backfill(t.Context(), outbox, audit, through, func() time.Time { return now })
	require.NoError(t, err)
	assert.Equal(t, 1, added, "only the published event the audit missed is recovered")
	added, err = messaging.Backfill(t.Context(), outbox, audit, through, func() time.Time { return now })
	require.NoError(t, err)
	assert.Equal(t, 0, added, "replaying the overlap adds nothing")
	var recovered entity.StatusEvent
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT event_id, occurred_at FROM cargo_events WHERE cargo_id = $1`,
		rows["old unaudited"].CargoID).Scan(&recovered.EventID, &recovered.OccurredAt))
	assert.Equal(t, rows["old unaudited"].EventID, recovered.EventID, "the original event id")
	assert.True(t, rows["old unaudited"].OccurredAt.Equal(recovered.OccurredAt), "the original time")
	var unpublishedAudited int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM cargo_events WHERE event_id = $1",
		rows["unpublished"].EventID).Scan(&unpublishedAudited))
	assert.Zero(t, unpublishedAudited, "an unpublished event is the relay's, not the backfill's")

	clean()
	assert.ElementsMatch(t, []string{"unpublished", "young audited"}, left(), "the recovered row is eligible for the next batch")
}

// countsAuditChecks counts the full outbox and audit reads.
type countsAuditChecks struct {
	database.OutboxQueue
	checks atomic.Int32
}

func (c *countsAuditChecks) OldestUnaudited(ctx context.Context) (*time.Time, error) {
	c.checks.Add(1)
	return c.OutboxQueue.OldestUnaudited(ctx)
}

func TestTheMissingAuditAgeIsCheckedAtMostOnceAMinute(t *testing.T) {
	env := newEventsEnv(t)
	env.startConsumer(t, env.audit) // the consumer lag needs a live group
	admin := kadm.NewClient(env.producer)
	require.Eventually(t, func() bool {
		groups, err := admin.Lag(t.Context(), messaging.AuditGroup)
		return err == nil && groups.Error() == nil && groups[messaging.AuditGroup].State == "Stable"
	}, 60*time.Second, 200*time.Millisecond, "the audit consumer never joined its group")
	outbox := &countsAuditChecks{OutboxQueue: env.outbox}
	clock := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	reader := sdkmetric.NewManualReader()
	require.NoError(t, messaging.RegisterLagMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"),
		outbox, admin, func() time.Time { return clock }))
	collect := func() (age float64, unpublished int64) {
		t.Helper()
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(t.Context(), &rm))
		found := 0
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				switch m.Name {
				case "gofloat.audit.oldest_missing_age":
					age = m.Data.(metricdata.Gauge[float64]).DataPoints[0].Value
					found++
				case "gofloat.outbox.unpublished":
					unpublished = m.Data.(metricdata.Gauge[int64]).DataPoints[0].Value
					found++
				}
			}
		}
		require.Equal(t, 2, found, "both gauges are reported")
		return age, unpublished
	}

	age, unpublished := collect()
	assert.Zero(t, age)
	assert.Zero(t, unpublished)
	assert.Equal(t, int32(1), outbox.checks.Load())

	// An event published an hour ago that the audit misses.
	event := env.queue(t, t.Context(), uuid.New(), entity.CargoStatusPending, entity.CargoStatusInTransit)
	_, err := env.pool.Exec(t.Context(), "UPDATE outbox SET published_at = $1 WHERE event_id = $2",
		clock.Add(-time.Hour), event.EventID)
	require.NoError(t, err)
	env.queue(t, t.Context(), uuid.New(), entity.CargoStatusPending, entity.CargoStatusInTransit)

	clock = clock.Add(59 * time.Second)
	age, unpublished = collect()
	assert.Zero(t, age, "within the minute, the last value")
	assert.Equal(t, int64(1), unpublished, "the cheap gauges follow every collection")
	assert.Equal(t, int32(1), outbox.checks.Load(), "no second full read within the minute")

	clock = clock.Add(time.Second)
	age, _ = collect()
	assert.InDelta(t, time.Hour.Seconds()+60, age, 0.001, "a minute later, read again")
	assert.Equal(t, int32(2), outbox.checks.Load())

	clock = clock.Add(30 * time.Second)
	age, _ = collect()
	assert.InDelta(t, time.Hour.Seconds()+90, age, 0.001, "the age of the event the last read found")
	assert.Equal(t, int32(2), outbox.checks.Load())
}
