package messaging

import (
	"context"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/logger"
)

// relayBatch is how many events one round publishes.
const relayBatch = 100

// Relay publishes the outbox to Kafka (Q8). Only the replica that holds the lock publishes, so events
// leave in outbox id order; the others wait as standbys. Each event is keyed by its cargo id, so one
// cargo's events stay in order on one partition. An event is marked published only after Kafka
// acknowledged it: a crash in between publishes it again, and the audit keeps one row per event_id.
type Relay struct {
	lock     database.SessionLock
	outbox   database.OutboxQueue
	producer *kgo.Client
	tracer   trace.Tracer
	now      func() time.Time
	// Idle is the wait after a round that published nothing, or while another replica is the relay.
	Idle time.Duration
}

// NewRelay returns a relay that produces with producer, an idempotent franz-go client.
func NewRelay(lock database.SessionLock, outbox database.OutboxQueue, producer *kgo.Client, tracerProvider trace.TracerProvider, now func() time.Time) *Relay {
	return &Relay{
		lock: lock, outbox: outbox, producer: producer, now: now, Idle: 500 * time.Millisecond,
		tracer: tracerProvider.Tracer("github.com/mayckol/gofloat/internal/infra/messaging"),
	}
}

// Run publishes until ctx ends, then gives the lock back. A failed round is logged and tried again.
func (r *Relay) Run(ctx context.Context) error {
	defer r.lock.Release(context.WithoutCancel(ctx))
	for {
		published, err := r.Publish(ctx)
		if err != nil && ctx.Err() == nil {
			logger.FromContext(ctx).Warn("outbox relay round failed", zap.Error(err))
		}
		if published > 0 && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(r.Idle):
		}
	}
}

// Publish runs one round: when this replica holds the lock, it publishes one batch and marks the events
// Kafka acknowledged. It returns how many it marked.
func (r *Relay) Publish(ctx context.Context) (int, error) {
	if !r.lock.Held(ctx) {
		held, err := r.lock.Acquire(ctx)
		if err != nil || !held {
			return 0, err
		}
		logger.FromContext(ctx).Info("outbox relay lock acquired")
	}
	messages, err := r.outbox.Unpublished(ctx, relayBatch)
	if err != nil || len(messages) == 0 {
		return 0, err
	}
	records := make([]*kgo.Record, len(messages))
	spans := make([]trace.Span, len(messages))
	for i, m := range messages {
		records[i], spans[i] = r.record(ctx, m)
	}
	results := r.producer.ProduceSync(ctx, records...)
	acked := make([]int64, 0, len(messages))
	var firstErr error
	for i, result := range results {
		if result.Err != nil {
			spans[i].RecordError(result.Err)
			spans[i].SetStatus(codes.Error, "not acknowledged")
			if firstErr == nil {
				firstErr = result.Err
			}
		} else {
			acked = append(acked, messages[i].ID)
		}
		spans[i].End()
	}
	if len(acked) > 0 {
		if err := r.outbox.MarkPublished(ctx, acked, r.now().UTC()); err != nil {
			return 0, err
		}
	}
	return len(acked), firstErr
}

// record builds the Kafka record of m, inside a producer span that continues the trace of the request
// that queued it.
func (r *Relay) record(ctx context.Context, m database.OutboxMessage) (*kgo.Record, trace.Span) {
	parent := otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(m.TraceContext))
	spanCtx, span := r.tracer.Start(parent, m.Type+" publish", trace.WithSpanKind(trace.SpanKindProducer))
	record := &kgo.Record{Topic: m.Type, Key: []byte(m.CargoID.String()), Value: m.Payload, Context: spanCtx}
	otel.GetTextMapPropagator().Inject(spanCtx, headerCarrier{record: record})
	return record, span
}
