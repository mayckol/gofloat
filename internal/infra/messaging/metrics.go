package messaging

import (
	"context"
	"errors"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"go.opentelemetry.io/otel/metric"

	"github.com/mayckol/gofloat/internal/infra/database"
)

// RegisterLagMetrics reports, at every collection, how far publication and the audit are behind:
//   - gofloat.outbox.unpublished: events Kafka has not acknowledged yet;
//   - gofloat.outbox.oldest_unpublished_age: seconds the oldest of them has waited;
//   - gofloat.audit.oldest_missing_age: seconds since the oldest published event missing from the audit
//     was published, 0 when the audit is caught up (alert at 24 h: Kafka keeps events 7 days);
//   - gofloat.kafka.consumer_lag: records of the status topic the audit group has not committed.
func RegisterLagMetrics(meter metric.Meter, outbox database.OutboxQueue, admin *kadm.Client, now func() time.Time) error {
	unpublished, err1 := meter.Int64ObservableGauge("gofloat.outbox.unpublished",
		metric.WithDescription("Outbox events Kafka has not acknowledged yet."))
	unpublishedAge, err2 := meter.Float64ObservableGauge("gofloat.outbox.oldest_unpublished_age", metric.WithUnit("s"),
		metric.WithDescription("Seconds the oldest unpublished outbox event has waited; 0 when none waits."))
	auditAge, err3 := meter.Float64ObservableGauge("gofloat.audit.oldest_missing_age", metric.WithUnit("s"),
		metric.WithDescription("Seconds since the oldest published event missing from the audit was published; 0 when none is missing."))
	consumerLag, err4 := meter.Int64ObservableGauge("gofloat.kafka.consumer_lag",
		metric.WithDescription("Records of the status topic the audit consumer group has not committed."))
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	_, err := meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		lag, outboxErr := outbox.Lag(ctx)
		if outboxErr == nil {
			o.ObserveInt64(unpublished, lag.Unpublished)
			o.ObserveFloat64(unpublishedAge, ageAt(now(), lag.OldestUnpublished))
			o.ObserveFloat64(auditAge, ageAt(now(), lag.OldestUnaudited))
		}
		groups, kafkaErr := admin.Lag(ctx, AuditGroup)
		if kafkaErr == nil {
			kafkaErr = groups.Error()
		}
		if kafkaErr == nil {
			group := groups[AuditGroup]
			o.ObserveInt64(consumerLag, group.Lag.TotalByTopic()[TopicStatusChanged].Lag)
		}
		return errors.Join(outboxErr, kafkaErr)
	}, unpublished, unpublishedAge, auditAge, consumerLag)
	return err
}

// ageAt is the seconds from since to now, 0 when there is nothing.
func ageAt(now time.Time, since *time.Time) float64 {
	if since == nil {
		return 0
	}
	return max(now.Sub(*since).Seconds(), 0)
}
