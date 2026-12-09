package entity

import (
	"time"

	"github.com/google/uuid"
)

// FacilityKind is what a facility is. Its values match the facility_kind database enum.
type FacilityKind string

// The kinds of facility.
const (
	FacilitySeaport   FacilityKind = "seaport"
	FacilityAirport   FacilityKind = "airport"
	FacilityTerminal  FacilityKind = "terminal"
	FacilityWarehouse FacilityKind = "warehouse"
	FacilityDepot     FacilityKind = "depot"
)

// FacilityKinds lists every kind, in the order of the enum.
var FacilityKinds = []string{"seaport", "airport", "terminal", "warehouse", "depot"}

// Facility is a place where cargo is received and handed over: a seaport, a terminal, a warehouse.
// Code never changes. OwnerClientID nil means public; set, only that client and internal:read see it.
// Times are UTC.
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
	DeactivatedBy string
	CreatedAt     time.Time
	CreatedBy     string
	UpdatedAt     time.Time
	UpdatedBy     string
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
