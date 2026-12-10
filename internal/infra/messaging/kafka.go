package messaging

import (
	"context"
	"errors"
	"fmt"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// AuditGroup is the consumer group that writes the audit. Its offsets are what the recovery procedure
// of docs/decisions.md resets.
const AuditGroup = "cargo-audit"

// EnsureTopics creates the status topic with partitions and its dead-letter topic, unless they exist.
// An existing topic keeps its partition count: changing it would move cargo ids between partitions.
func EnsureTopics(ctx context.Context, client *kgo.Client, partitions int32) error {
	admin := kadm.NewClient(client)
	for topic, count := range map[string]int32{TopicStatusChanged: partitions, TopicStatusChangedDLQ: 1} {
		created, err := admin.CreateTopic(ctx, count, 1, nil, topic)
		if err == nil {
			err = created.Err
		}
		if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("create topic %s: %w", topic, err)
		}
	}
	return nil
}

// headerCarrier lets the OpenTelemetry propagator read and write the trace context in record headers.
type headerCarrier struct {
	record *kgo.Record
}

func (c headerCarrier) Get(key string) string {
	for _, h := range c.record.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

func (c headerCarrier) Set(key, value string) {
	for i, h := range c.record.Headers {
		if h.Key == key {
			c.record.Headers[i].Value = []byte(value)
			return
		}
	}
	c.record.Headers = append(c.record.Headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

func (c headerCarrier) Keys() []string {
	keys := make([]string, len(c.record.Headers))
	for i, h := range c.record.Headers {
		keys[i] = h.Key
	}
	return keys
}
