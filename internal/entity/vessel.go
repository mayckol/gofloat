package entity

import (
	"time"

	"github.com/google/uuid"
)

// Location is where something is (A6): coordinates, a facility, or both. A stored location always
// has coordinates; a facility-only location takes the facility's. FacilityCode nil means at sea.
// Latitude and Longitude are nil only in the customer view (Q34), which never shows coordinates.
type Location struct {
	Latitude     *float64
	Longitude    *float64
	FacilityCode *string
	// facilityOwner is the owner of the facility, nil when it is public. It decides whether the
	// customer view may name the facility, and is never shown.
	facilityOwner *uuid.UUID
}

// NewLocation returns a stored location: coordinates plus an optional facility code and its owner.
func NewLocation(latitude, longitude float64, facilityCode *string, facilityOwner *uuid.UUID) Location {
	return Location{Latitude: &latitude, Longitude: &longitude, FacilityCode: facilityCode, facilityOwner: facilityOwner}
}

// SameAs reports whether l and other name the same coordinates and facility.
func (l Location) SameAs(other Location) bool {
	return equalPtr(l.Latitude, other.Latitude) && equalPtr(l.Longitude, other.Longitude) &&
		equalPtr(l.FacilityCode, other.FacilityCode)
}

// ViewFor returns l as p may see it. Without internal:read the coordinates are left out, and a facility
// p may not see (another client's private site) is left out too, so the location reads as at sea.
func (l Location) ViewFor(p Principal) Location {
	if p.Role.Has(PermInternalRead) {
		return l
	}
	view := Location{}
	if l.FacilityCode != nil && (l.facilityOwner == nil || *l.facilityOwner == p.ID) {
		view.FacilityCode = l.FacilityCode
	}
	return view
}

// Vessel is a ship that carries cargo. Location is nil until one is reported. CreatedBy, UpdatedBy and
// DeletedBy are client ids (Q27). A deleted vessel (A3) keeps its row and history; Times are UTC.
type Vessel struct {
	ID             uuid.UUID
	Name           string
	CapacityTonnes float64
	Location       *Location
	Version        int64
	CreatedAt      time.Time
	CreatedBy      uuid.UUID
	UpdatedAt      time.Time
	UpdatedBy      uuid.UUID
	DeletedAt      *time.Time
	DeletedBy      uuid.UUID
}

// VesselChanges are the fields PATCH may change. A nil field stays as it is.
type VesselChanges struct {
	Name           *string
	CapacityTonnes *float64
}

// Deleted reports whether v was soft-deleted.
func (v Vessel) Deleted() bool {
	return v.DeletedAt != nil
}

// Edit applies c to v.
func (v *Vessel) Edit(c VesselChanges) {
	v.Name = valueOr(c.Name, v.Name)
	v.CapacityTonnes = valueOr(c.CapacityTonnes, v.CapacityTonnes)
}

// MoveTo sets the location of v. It reports false, and changes nothing, when v is already there.
func (v *Vessel) MoveTo(l Location) bool {
	if v.Location != nil && v.Location.SameAs(l) {
		return false
	}
	v.Location = &l
	return true
}

// Delete marks v deleted by client at at.
func (v *Vessel) Delete(by uuid.UUID, at time.Time) {
	v.DeletedAt, v.DeletedBy = &at, by
}

// DeletedFrom reports whether v was deleted by client by in the change made at version: a DELETE
// that reached the server once already, sent again (for example re-sent by nginx after a timeout).
func (v Vessel) DeletedFrom(by uuid.UUID, version int64) bool {
	return v.Deleted() && v.DeletedBy == by && v.Version == version+1
}

// ViewFor returns v as p may see it: its location through Location.ViewFor (Q34).
func (v Vessel) ViewFor(p Principal) Vessel {
	if v.Location != nil {
		view := v.Location.ViewFor(p)
		v.Location = &view
	}
	return v
}

// VesselPosition is one row of a vessel's add-only position log (Q19, A4). CorrectsID and Note are
// set on a correction, which fixes an earlier row of the same vessel.
type VesselPosition struct {
	ID         uuid.UUID
	VesselID   uuid.UUID
	Location   Location
	RecordedAt time.Time
	CorrectsID *uuid.UUID
	Note       *string
	CreatedBy  uuid.UUID
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
