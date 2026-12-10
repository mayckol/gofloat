package messaging_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/messaging"
)

func TestStatusEventRoundTrip(t *testing.T) {
	event := entity.StatusEvent{
		EventID: uuid.New(), CargoID: uuid.New(), OldStatus: entity.CargoStatusPending,
		NewStatus: entity.CargoStatusInTransit, OccurredAt: time.Date(2026, 5, 1, 10, 0, 0, 123000, time.UTC),
	}
	payload, err := messaging.EncodeStatusEvent(event)
	require.NoError(t, err)
	assert.JSONEq(t, `{"event_id":"`+event.EventID.String()+`","cargo_id":"`+event.CargoID.String()+
		`","old_status":"pending","new_status":"in_transit","occurred_at":"2026-05-01T10:00:00.000123Z"}`, string(payload))
	decoded, err := messaging.DecodeStatusEvent(payload)
	require.NoError(t, err)
	assert.Equal(t, event, decoded)
}

func TestDecodeStatusEventRejectsWhatItCannotUse(t *testing.T) {
	for _, payload := range []string{
		`not json`,
		`{}`,
		`{"cargo_id":"019af0d0-0000-7000-8000-000000000001","new_status":"delivered","occurred_at":"2026-05-01T10:00:00Z"}`,
		`{"event_id":"019af0d0-0000-7000-8000-000000000002","cargo_id":"019af0d0-0000-7000-8000-000000000001",
			"old_status":"pending","new_status":"lost","occurred_at":"2026-05-01T10:00:00Z"}`,
		`{"event_id":"019af0d0-0000-7000-8000-000000000002","cargo_id":"019af0d0-0000-7000-8000-000000000001",
			"new_status":"delivered","occurred_at":"2026-05-01T10:00:00Z"}`,
	} {
		_, err := messaging.DecodeStatusEvent([]byte(payload))
		assert.Error(t, err, payload)
	}
}
