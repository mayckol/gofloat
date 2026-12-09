package entity_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/mayckol/gofloat/internal/entity"
)

func TestFacilityVisibleTo(t *testing.T) {
	clientA, clientB := uuid.New(), uuid.New()
	public := entity.Facility{Code: "NLRTM"}
	privateOfA := entity.Facility{Code: "ACME-WH01", OwnerClientID: &clientA}

	tests := []struct {
		name     string
		facility entity.Facility
		caller   entity.Principal
		want     bool
	}{
		{"a public facility is seen by any viewer", public, entity.Principal{ID: clientB, Role: entity.RoleViewer}, true},
		{"the owner sees its private facility", privateOfA, entity.Principal{ID: clientA, Role: entity.RoleViewer}, true},
		{"another client does not see it", privateOfA, entity.Principal{ID: clientB, Role: entity.RoleOperator}, false},
		{"internal:read sees it", privateOfA, entity.Principal{ID: clientB, Role: entity.RoleTracker}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.facility.VisibleTo(tt.caller))
		})
	}
}

func TestFacilityDeactivateAndReactivateReportOnlyARealChange(t *testing.T) {
	by := uuid.New()
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	f := entity.Facility{Code: "ACME-WH01"}

	assert.False(t, f.Reactivate(), "an active facility is not reactivated")
	assert.True(t, f.Deactivate(by, at))
	assert.Equal(t, &at, f.DeactivatedAt)
	assert.Equal(t, by, f.DeactivatedBy)
	assert.False(t, f.Deactivate(uuid.New(), at.Add(time.Hour)), "a second deactivation changes nothing")
	assert.Equal(t, by, f.DeactivatedBy, "the first deactivation is kept")
	assert.True(t, f.Reactivate())
	assert.True(t, f.Active())
	assert.Equal(t, uuid.Nil, f.DeactivatedBy)
}

func TestFacilityEditChangesOnlyTheFieldsSent(t *testing.T) {
	name := "Acme Main Warehouse"
	latitude := 0.0
	f := entity.Facility{Name: "Acme Warehouse 1", Kind: "warehouse", Latitude: 51.9, Longitude: 4.1}

	f.Edit(entity.FacilityChanges{Name: &name, Latitude: &latitude})

	assert.Equal(t, entity.Facility{Name: name, Kind: "warehouse", Latitude: 0, Longitude: 4.1}, f)
}
