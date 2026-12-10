package messaging

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/logger"
)

// Consumer writes each status event from Kafka into the audit (FR-22). It handles a partition's records
// in order and commits their offsets only after the audit rows committed, so a crash replays them and the
// unique event_id keeps one row each. A message it can never store goes to the dead-letter topic; a
// database error is retried with backoff, holding the partition, until it succeeds or the worker stops.
type Consumer struct {
	client *kgo.Client
	audit  database.AuditStore
	tracer trace.Tracer
	now    func() time.Time
	// RetryMin and RetryMax bound the backoff between database retries.
	RetryMin, RetryMax time.Duration
}

// NewConsumer returns a consumer on client, a member of AuditGroup made with ConsumerOptions.
func NewConsumer(client *kgo.Client, audit database.AuditStore, tracerProvider trace.TracerProvider, now func() time.Time) *Consumer {
	return &Consumer{
		client: client, audit: audit, now: now, RetryMin: 100 * time.Millisecond, RetryMax: 5 * time.Second,
		tracer: tracerProvider.Tracer("github.com/mayckol/gofloat/internal/infra/messaging"),
	}
}

// ConsumerOptions are the franz-go options of the audit consumer: the group, the topic, manual commits,
// and no rebalance while a poll's records are being stored.
func ConsumerOptions() []kgo.Opt {
	return []kgo.Opt{
		kgo.ConsumerGroup(AuditGroup),
		kgo.ConsumeTopics(TopicStatusChanged),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	}
}

// Run consumes until ctx ends.
func (c *Consumer) Run(ctx context.Context) error {
	log := logger.FromContext(ctx)
	for {
		fetches := c.client.PollFetches(ctx)
		if ctx.Err() != nil {
			c.client.AllowRebalance()
			return nil
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			log.Warn("kafka fetch failed", zap.String("topic", topic), zap.Int32("partition", partition), zap.Error(err))
		})
		for record := range fetches.RecordsAll() {
			if err := c.handle(ctx, record); err != nil {
				c.client.AllowRebalance() // only a stop ends handle early: nothing is committed
				return nil
			}
		}
		if err := c.client.CommitUncommittedOffsets(ctx); err != nil && ctx.Err() == nil {
			log.Warn("kafka offset commit failed", zap.Error(err))
		}
		c.client.AllowRebalance()
	}
}

// handle stores one record, or sends it to the dead-letter topic. It returns an error only when ctx ended.
func (c *Consumer) handle(ctx context.Context, record *kgo.Record) error {
	parent := otel.GetTextMapPropagator().Extract(ctx, headerCarrier{record: record})
	ctx, span := c.tracer.Start(parent, record.Topic+" process", trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()
	log := logger.FromContext(ctx).With(zap.String("topic", record.Topic), zap.Int32("partition", record.Partition),
		zap.Int64("offset", record.Offset))

	event, err := DecodeStatusEvent(record.Value)
	if err != nil {
		span.SetStatus(codes.Error, "dead letter")
		log.Warn("status event cannot be stored: sent to the dead-letter topic", zap.Error(err))
		dead := &kgo.Record{Topic: TopicStatusChangedDLQ, Key: record.Key, Value: record.Value, Headers: record.Headers}
		return c.retry(ctx, log, "dead-letter produce", func() error { return c.client.ProduceSync(ctx, dead).FirstErr() })
	}
	return c.retry(ctx, log, "audit insert", func() error {
		inserted, err := c.audit.Insert(ctx, event, c.now().UTC())
		if err == nil {
			log.Info("status event audited", zap.Stringer("event_id", event.EventID), zap.Stringer("cargo_id", event.CargoID),
				zap.String("new_status", string(event.NewStatus)), zap.Bool("duplicate", !inserted))
		}
		return err
	})
}

// retry runs fn until it succeeds, waiting longer after each failure, and returns ctx's error if the
// worker stops first.
func (c *Consumer) retry(ctx context.Context, log *zap.Logger, what string, fn func() error) error {
	wait := c.RetryMin
	for {
		err := fn()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Warn(what+" failed: retrying", zap.Duration("in", wait), zap.Error(err))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, c.RetryMax)
	}
}

// Backfill copies the published events the audit misses, in outbox id order up to and including
// through, into the audit with their original event_id and occurred_at. It is the recovery step of
// docs/decisions.md for a consumer offset Kafka no longer holds. Running it twice, or alongside the
// consumer, is safe: the audit keeps one row per event_id. It returns how many rows it added.
func Backfill(ctx context.Context, outbox database.OutboxQueue, audit database.AuditStore, through int64, now func() time.Time) (int, error) {
	added := 0
	var after int64
	for {
		messages, err := outbox.Unaudited(ctx, after, through, relayBatch)
		if err != nil || len(messages) == 0 {
			return added, err
		}
		for _, m := range messages {
			event, err := DecodeStatusEvent(m.Payload)
			if err != nil {
				return added, fmt.Errorf("outbox %d: %w", m.ID, err)
			}
			inserted, err := audit.Insert(ctx, event, now().UTC())
			if err != nil {
				return added, fmt.Errorf("outbox %d: %w", m.ID, err)
			}
			if inserted {
				added++
			}
			after = m.ID
		}
	}
}
