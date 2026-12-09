package entity_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/mayckol/gofloat/internal/entity"
)

func TestLocationViewFor(t *testing.T) {
	owner := entity.Principal{ID: uuid.New(), Role: entity.RoleOperator}
	other := entity.Principal{ID: uuid.New(), Role: entity.RoleViewer}
	platform := entity.Principal{ID: uuid.New(), Role: entity.RoleTracker}
	private, public := "ACME-WH01", "NLRTM"
	atPrivate := entity.NewLocation(51.9, 4.1, &private, &owner.ID)
	atPublic := entity.NewLocation(51.9, 4.1, &public, nil)
	atSea := entity.NewLocation(-10, 20, nil, nil)
	tests := []struct {
		name     string
		location entity.Location
		viewer   entity.Principal
		want     entity.Location
	}{
		{"internal:read sees it all", atPrivate, platform, atPrivate},
		{"the owner sees its private facility", atPrivate, owner, entity.Location{FacilityCode: &private}},
		{"another client sees no facility", atPrivate, other, entity.Location{}},
		{"a public facility is seen by all", atPublic, other, entity.Location{FacilityCode: &public}},
		{"at sea shows nothing", atSea, other, entity.Location{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.location.ViewFor(tt.viewer)

			assert.True(t, got.SameAs(tt.want), "got %+v", got)
		})
	}
}

func TestVesselMoveToReportsOnlyAChange(t *testing.T) {
	code := "NLRTM"
	v := entity.Vessel{}

	first := v.MoveTo(entity.NewLocation(1, 2, &code, nil))
	same := v.MoveTo(entity.NewLocation(1, 2, &code, nil))
	atSea := v.MoveTo(entity.NewLocation(1, 2, nil, nil))

	assert.True(t, first)
	assert.False(t, same)
	assert.True(t, atSea, "leaving the facility at the same coordinates is a change")
}

func TestVesselDeletedFromRecognisesTheSameDeleteOnly(t *testing.T) {
	by := uuid.New()
	v := entity.Vessel{Version: 4}
	v.Delete(by, v.CreatedAt)

	assert.True(t, v.DeletedFrom(by, 3), "the DELETE sent with If-Match 3 made version 4")
	assert.False(t, v.DeletedFrom(by, 4))
	assert.False(t, v.DeletedFrom(uuid.New(), 3))
}
