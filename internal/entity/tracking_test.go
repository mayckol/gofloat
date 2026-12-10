package entity_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/mayckol/gofloat/internal/entity"
)

func TestCargoCanChangeStatusTo(t *testing.T) {
	allowed := map[[2]entity.CargoStatus]bool{
		{entity.CargoStatusPending, entity.CargoStatusInTransit}:   true,
		{entity.CargoStatusInTransit, entity.CargoStatusDelivered}: true,
	}
	statuses := []entity.CargoStatus{
		entity.CargoStatusPending, entity.CargoStatusInTransit, entity.CargoStatusDelivered, entity.CargoStatusCancelled,
	}
	for _, from := range statuses {
		for _, to := range statuses {
			got := entity.Cargo{Status: from}.CanChangeStatusTo(to)
			assert.Equal(t, allowed[[2]entity.CargoStatus{from, to}], got, "%s -> %s", from, to)
		}
	}
}

// position is a vessel position at location, after the vessel was at previous.
func position(at time.Time, location, previous entity.Location) entity.HistoryItem {
	return entity.HistoryItem{
		TrackingEntry: entity.TrackingEntry{
			ID: uuid.New(), Source: entity.SourceVesselPosition, RecordedAt: at, CreatedBy: uuid.New(),
			Location: &location,
		},
		Previous: &previous,
	}
}

func TestHistoryViewFor(t *testing.T) {
	customer := entity.Principal{ID: uuid.New(), Role: entity.RoleOperator}
	stranger := entity.Principal{ID: uuid.New(), Role: entity.RoleOperator}
	platform := entity.Principal{ID: uuid.New(), Role: entity.RoleTracker}
	port, warehouse := "NLRTM", "ACME-WH01"
	at := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	entry := entity.HistoryItem{TrackingEntry: entity.TrackingEntry{
		ID: uuid.New(), Source: entity.SourceManual, RecordedAt: at, CreatedBy: platform.ID,
		Location: new(entity.NewLocation(5, 6, &port, nil)), CorrectsID: new(uuid.New()),
	}, CorrectedBy: new(uuid.New())}
	atPort := entity.NewLocation(51.9, 4.1, &port, nil)
	atSea := entity.NewLocation(52, 3, nil, nil)
	atWarehouse := entity.NewLocation(51.9, 4.2, &warehouse, &customer.ID)
	rows := []entity.HistoryItem{
		entry,
		position(at.Add(1*time.Second), atSea, atPort),       // leaves the port
		position(at.Add(2*time.Second), atSea, atSea),        // still at sea
		position(at.Add(3*time.Second), atWarehouse, atSea),  // arrives at a private site
		position(at.Add(4*time.Second), atPort, atWarehouse), // straight from the site to the port
	}

	items, used := entity.ViewFor(rows, platform, 10)
	assert.Equal(t, 5, used)
	assert.Len(t, items, 5, "the platform sees every row as it is")
	assert.Equal(t, entry.CreatedBy, items[0].CreatedBy)
	assert.Nil(t, items[1].Previous)

	calls := func(items []entity.HistoryItem) []string {
		var out []string
		for _, item := range items {
			code := "-"
			if item.Location != nil && item.Location.FacilityCode != nil {
				code = *item.Location.FacilityCode
			}
			out = append(out, string(item.Source)+" "+code)
		}
		return out
	}
	items, used = entity.ViewFor(rows, customer, 10)
	assert.Equal(t, 5, used)
	assert.Equal(t, []string{"manual NLRTM", "departure NLRTM", "arrival ACME-WH01", "departure ACME-WH01", "arrival NLRTM"}, calls(items))
	assert.Equal(t, uuid.Nil, items[0].CreatedBy)
	assert.Nil(t, items[0].CorrectsID)
	assert.Nil(t, items[0].CorrectedBy)
	assert.Nil(t, items[0].Location.Latitude, "no coordinates in the customer view")

	items, _ = entity.ViewFor(rows, stranger, 10)
	assert.Equal(t, []string{"manual NLRTM", "departure NLRTM", "arrival NLRTM"}, calls(items),
		"another customer's site is never named")

	items, used = entity.ViewFor(rows, customer, 3)
	assert.Equal(t, []string{"manual NLRTM", "departure NLRTM", "arrival ACME-WH01"}, calls(items))
	assert.Equal(t, 4, used, "the sea position gives nothing, and the next row would pass the limit")
	items, used = entity.ViewFor(rows[4:], customer, 1)
	assert.Len(t, items, 2, "a first row is kept whole, so the page moves forward")
	assert.Equal(t, 1, used)
}
