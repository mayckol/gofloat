package entity_test

import (
	"testing"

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
