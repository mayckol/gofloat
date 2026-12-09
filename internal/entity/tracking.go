package entity

import (
	"time"

	"github.com/google/uuid"
)

// TrackingSource says where a history item comes from. The first four are stored tracking entries; the
// others exist only in a read of the history.
type TrackingSource string

const (
	SourceCreated      TrackingSource = "created"
	SourceManual       TrackingSource = "manual"
	SourceStatusChange TrackingSource = "status_change"
	SourceCorrection   TrackingSource = "correction"
	// SourceVesselPosition is a position of the cargo's vessel while the cargo was in transit (internal view).
	SourceVesselPosition TrackingSource = "vessel_position"
	// SourceArrival and SourceDeparture are the facility calls the customer view shows instead of positions (Q34).
	SourceArrival   TrackingSource = "arrival"
	SourceDeparture TrackingSource = "departure"
)

// TrackingVisibility says whether a customer system sees an entry (Q34).
type TrackingVisibility string

const (
	VisibilityInternal TrackingVisibility = "internal"
	VisibilityCustomer TrackingVisibility = "customer"
)

// TrackingVisibilities lists every visibility, in the order of the database enum.
var TrackingVisibilities = []string{string(VisibilityInternal), string(VisibilityCustomer)}

// TrackingEntry is one row of a cargo's add-only history (A4). Location is nil on an automatic entry
// written while the vessel had none. CorrectsID and Note are set on a correction.
type TrackingEntry struct {
	ID           uuid.UUID
	CargoID      uuid.UUID
	VesselID     uuid.UUID
	Location     *Location
	StatusAtTime CargoStatus
	Source       TrackingSource
	Visibility   TrackingVisibility
	Note         *string
	RecordedAt   time.Time
	CorrectsID   *uuid.UUID
	CreatedBy    uuid.UUID
}

// HistoryItem is one item of a cargo's history: a tracking entry, a vessel position, or (customer view)
// an arrival or a departure. CorrectedBy is the correction that replaced it. On a vessel position,
// Previous is where the vessel was before it in the transit, which the customer view compares against.
type HistoryItem struct {
	TrackingEntry
	CorrectedBy *uuid.UUID
	Previous    *Location
}

// ViewFor returns the history rows as p may see them, at most limit items, and how many rows it used.
// With internal:read every row is an item as it is. Otherwise (Q34) a vessel position becomes the
// departure from and arrival at the facilities it changes between, or nothing at sea; locations lose
// their coordinates and any facility p may not see; who wrote an entry and its corrections are left
// out. Rows the customer may not see at all are already filtered out by the query. A first row that
// gives two items is kept whole, so a page always moves forward.
func ViewFor(rows []HistoryItem, p Principal, limit int) (items []HistoryItem, used int) {
	internal := p.Role.Has(PermInternalRead)
	for _, row := range rows {
		if len(items) == limit {
			break
		}
		next := []HistoryItem{row.internalView()}
		if !internal {
			next = row.customerView(p)
		}
		if len(items) > 0 && len(items)+len(next) > limit {
			break
		}
		items = append(items, next...)
		used++
	}
	return items, used
}

func (h HistoryItem) internalView() HistoryItem {
	h.Previous = nil
	return h
}

func (h HistoryItem) customerView(p Principal) []HistoryItem {
	if h.Source != SourceVesselPosition {
		if h.Location != nil {
			h.Location = new(h.Location.ViewFor(p))
		}
		h.CreatedBy, h.CorrectsID, h.CorrectedBy, h.Previous = uuid.Nil, nil, nil, nil
		return []HistoryItem{h}
	}
	from, to := visibleFacility(h.Previous, p), visibleFacility(h.Location, p)
	if equalPtr(from, to) {
		return nil
	}
	var calls []HistoryItem
	if from != nil {
		calls = append(calls, h.call(SourceDeparture, from))
	}
	if to != nil {
		calls = append(calls, h.call(SourceArrival, to))
	}
	return calls
}

// call is the arrival or departure at facility that position h shows.
func (h HistoryItem) call(source TrackingSource, facility *string) HistoryItem {
	return HistoryItem{TrackingEntry: TrackingEntry{
		ID: h.ID, CargoID: h.CargoID, VesselID: h.VesselID, Location: &Location{FacilityCode: facility},
		Source: source, RecordedAt: h.RecordedAt,
	}}
}

func visibleFacility(l *Location, p Principal) *string {
	if l == nil {
		return nil
	}
	return l.ViewFor(p).FacilityCode
}

// StatusEvent is a committed status change, published to Kafka through the outbox (Q8, FR-19).
type StatusEvent struct {
	EventID    uuid.UUID
	CargoID    uuid.UUID
	OldStatus  CargoStatus
	NewStatus  CargoStatus
	OccurredAt time.Time
}
