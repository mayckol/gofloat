// Package messaging holds the cargo status event as it travels through the outbox and Kafka (Q7, Q8).
package messaging

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
)

// TopicStatusChanged is the Kafka topic, and the outbox type, of cargo status events (FR-19).
const TopicStatusChanged = "cargo.status_changed"

// TopicStatusChangedDLQ receives the messages the consumer can never store, unchanged (FR-22).
const TopicStatusChangedDLQ = TopicStatusChanged + ".dlq"

// statuses are the values of the cargo_status enum: any other status could never be stored.
var statuses = []entity.CargoStatus{
	entity.CargoStatusPending, entity.CargoStatusInTransit, entity.CargoStatusDelivered, entity.CargoStatusCancelled,
}

// statusChanged is the JSON payload of a status event: {event_id, cargo_id, old_status, new_status, occurred_at}.
type statusChanged struct {
	EventID    uuid.UUID          `json:"event_id"`
	CargoID    uuid.UUID          `json:"cargo_id"`
	OldStatus  entity.CargoStatus `json:"old_status"`
	NewStatus  entity.CargoStatus `json:"new_status"`
	OccurredAt time.Time          `json:"occurred_at"`
}

// EncodeStatusEvent returns the payload of e.
func EncodeStatusEvent(e entity.StatusEvent) ([]byte, error) {
	return json.Marshal(statusChanged(e))
}

// DecodeStatusEvent reads a payload that EncodeStatusEvent wrote. A payload that is not one is an error:
// the consumer sends it to the dead-letter topic (FR-22).
func DecodeStatusEvent(payload []byte) (entity.StatusEvent, error) {
	var e statusChanged
	if err := json.Unmarshal(payload, &e); err != nil {
		return entity.StatusEvent{}, fmt.Errorf("decode status event: %w", err)
	}
	if e.EventID == uuid.Nil || e.CargoID == uuid.Nil || e.OccurredAt.IsZero() {
		return entity.StatusEvent{}, errors.New("decode status event: a required field is missing")
	}
	if !slices.Contains(statuses, e.OldStatus) || !slices.Contains(statuses, e.NewStatus) {
		return entity.StatusEvent{}, errors.New("decode status event: unknown status")
	}
	return entity.StatusEvent(e), nil
}
