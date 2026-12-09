package entity

import (
	"time"

	"github.com/google/uuid"
)

// FacilityKind is what a facility is: one of FacilityKinds, the values of the facility_kind database enum.
type FacilityKind string

// FacilityKinds lists every kind, in the order of the enum.
var FacilityKinds = []string{"seaport", "airport", "terminal", "warehouse", "depot"}

// Facility is a place where cargo is received and handed over: a seaport, a terminal, a warehouse.
// Code never changes. OwnerClientID nil means public; set, only that client and internal:read see it.
// CreatedBy, UpdatedBy and DeactivatedBy are client ids (Q27); uuid.Nil means none, as on the seaports
// the migration wrote and on an active facility. Times are UTC.
type Facility struct {
	Code          string
	UNLOCODE      *string
	Name          string
	Kind          FacilityKind
	Latitude      float64
	Longitude     float64
	OwnerClientID *uuid.UUID
	Version       int64
	DeactivatedAt *time.Time
	DeactivatedBy uuid.UUID
	CreatedAt     time.Time
	CreatedBy     uuid.UUID
	UpdatedAt     time.Time
	UpdatedBy     uuid.UUID
}

// FacilityChanges are the fields an edit may change. A nil field stays as it is.
type FacilityChanges struct {
	Name      *string
	Kind      *FacilityKind
	Latitude  *float64
	Longitude *float64
}

// VisibleTo reports whether p may see f: a public facility, its own private one, or any with internal:read.
func (f Facility) VisibleTo(p Principal) bool {
	if f.OwnerClientID == nil || p.Role.Has(PermInternalRead) {
		return true
	}
	return *f.OwnerClientID == p.ID
}

// Active reports whether f has not been deactivated.
func (f Facility) Active() bool {
	return f.DeactivatedAt == nil
}

// Edit applies c to f.
func (f *Facility) Edit(c FacilityChanges) {
	f.Name = valueOr(c.Name, f.Name)
	f.Kind = valueOr(c.Kind, f.Kind)
	f.Latitude = valueOr(c.Latitude, f.Latitude)
	f.Longitude = valueOr(c.Longitude, f.Longitude)
}

// Deactivate marks f deactivated by client at at. It reports false, and changes nothing, when f is
// already deactivated.
func (f *Facility) Deactivate(by uuid.UUID, at time.Time) bool {
	if !f.Active() {
		return false
	}
	f.DeactivatedAt, f.DeactivatedBy = &at, by
	return true
}

// Reactivate clears the deactivation of f. It reports false, and changes nothing, when f is active.
func (f *Facility) Reactivate() bool {
	if f.Active() {
		return false
	}
	f.DeactivatedAt, f.DeactivatedBy = nil, uuid.Nil
	return true
}

func valueOr[T any](v *T, fallback T) T {
	if v == nil {
		return fallback
	}
	return *v
}
