package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/pkg/apperr"
)

var (
	errTrackingCargoClosed = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "tracking.cargo_closed",
		Detail: "The cargo is delivered or cancelled: only corrections can be added to its history.",
	}
	errTrackingEntryNotFound = &apperr.Error{
		Kind: apperr.ErrNotFound, Code: "tracking.not_found", Detail: "The cargo has no tracking entry with this id.",
	}
	errTrackingNotCorrectable = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "tracking.not_correctable",
		Detail: "Only a manual entry can be corrected. Correct the vessel position instead.",
		Fields: []apperr.FieldError{{Field: "corrects_id", Message: "is not a manual entry"}},
	}
	errTrackingAlreadyCorrected = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "tracking.already_corrected", Detail: "The entry was already corrected.",
	}
)

// TrackingReport is a location a client reports for a cargo (UC-07), or a correction of an earlier report
// when CorrectsID is set (UC-14). A nil Visibility takes the default.
type TrackingReport struct {
	Location   entity.Location
	Note       *string
	Visibility *entity.TrackingVisibility
	CorrectsID *uuid.UUID
}

// HistoryListQuery is one page of a cargo's history: up to Limit items after the item (AfterRecordedAt,
// AfterID), oldest first. The zero key starts at the oldest.
type HistoryListQuery struct {
	AfterRecordedAt time.Time
	AfterID         uuid.UUID
	Limit           int
}

// HistoryPage is one page of a history as the caller may see it. Last is the key of the last row the page
// used, the next page's cursor when More.
type HistoryPage struct {
	Items  []entity.HistoryItem
	More   bool
	LastAt time.Time
	LastID uuid.UUID
}

// Tracking adds to and reads cargo histories. Every history it returns is already in the caller's view (Q34).
type Tracking struct {
	cargoes    database.CargoStore
	entries    database.TrackingStore
	facilities FacilityLocker
	keys       database.IdempotencyStore
	tx         database.TxManager
	now        func() time.Time
}

// NewTracking returns the service.
func NewTracking(cargoes database.CargoStore, entries database.TrackingStore, facilities FacilityLocker,
	keys database.IdempotencyStore, tx database.TxManager, now func() time.Time,
) *Tracking {
	return &Tracking{cargoes: cargoes, entries: entries, facilities: facilities, keys: keys, tx: tx, now: now}
}

// Add writes the manual entry, or the correction, that r reports for cargo id, and returns answer of it
// in p's view. With a key, a retry of the same report replays the first answer (Q16).
func (s *Tracking) Add(ctx context.Context, p entity.Principal, cargoID uuid.UUID, r TrackingReport, key *entity.IdempotencyKey,
	answer func(entity.HistoryItem) (entity.Answer, error),
) (entity.Answer, error) {
	work := func(ctx context.Context) (entity.HistoryItem, error) { return s.add(ctx, p, cargoID, r) }
	return once(ctx, s.tx, s.keys, s.now().UTC(), p, key, work, answer)
}

func (s *Tracking) add(ctx context.Context, p entity.Principal, cargoID uuid.UUID, r TrackingReport) (entity.HistoryItem, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return entity.HistoryItem{}, fmt.Errorf("tracking entry id: %w", err)
	}
	entry := entity.TrackingEntry{
		ID: id, CargoID: cargoID, Source: entity.SourceManual, Note: r.Note, CorrectsID: r.CorrectsID, CreatedBy: p.ID,
	}
	lockFacility := func(ctx context.Context, p entity.Principal, code string) (entity.Facility, error) {
		return s.facilities.LockForOwner(ctx, p, p, code)
	}
	err = s.tx.WithTx(ctx, func(ctx context.Context) error {
		// As a booking, the report keeps its facility locked, so a deactivation cannot pass it by (Q42).
		location, err := resolveLocation(ctx, lockFacility, p, r.Location)
		if err != nil {
			return err
		}
		entry.Location = &location
		// The lock orders the entry after any status change that is committing.
		c, err := s.cargoes.Lock(ctx, cargoScope(p), cargoID)
		if err != nil {
			return cargoStoreError(err)
		}
		entry.VesselID, entry.StatusAtTime, entry.RecordedAt = c.VesselID, c.Status, s.now().UTC()
		entry.Visibility = reportVisibility(p, c, r.Visibility)
		if r.CorrectsID != nil {
			if err := s.correct(ctx, p, &entry); err != nil {
				return err
			}
		} else if c.Closed() {
			return errTrackingCargoClosed
		}
		return s.entries.Insert(ctx, entry)
	})
	if database.IsConstraint(err, "tracking_entries_corrects_id_key") {
		return entity.HistoryItem{}, errTrackingAlreadyCorrected
	}
	if err != nil {
		return entity.HistoryItem{}, err
	}
	items, _ := entity.ViewFor([]entity.HistoryItem{{TrackingEntry: entry}}, p, 1)
	return items[0], nil
}

// correct makes entry the correction of the manual entry it names, with that entry's visibility (Q34)
// and time (Q41). Corrections are allowed on any cargo status (UC-14). An entry p may not see is not
// found, as an unknown one, so p does not learn it exists.
func (s *Tracking) correct(ctx context.Context, p entity.Principal, entry *entity.TrackingEntry) error {
	wrong, err := s.entries.Get(ctx, entry.CargoID, *entry.CorrectsID)
	if errors.Is(err, database.ErrNotFound) {
		return errTrackingEntryNotFound
	}
	if err != nil {
		return err
	}
	if wrong.Visibility != entity.VisibilityCustomer && !p.Role.Has(entity.PermInternalRead) {
		return errTrackingEntryNotFound
	}
	if wrong.Source != entity.SourceManual {
		return errTrackingNotCorrectable
	}
	entry.Source, entry.Visibility, entry.RecordedAt = entity.SourceCorrection, wrong.Visibility, wrong.RecordedAt
	return nil
}

// reportVisibility is who sees a manual entry (Q34): the owner's own reports are always for the customer;
// a platform system's default to internal.
func reportVisibility(p entity.Principal, c entity.Cargo, asked *entity.TrackingVisibility) entity.TrackingVisibility {
	if p.ID == c.OwnerClientID {
		return entity.VisibilityCustomer
	}
	return valueOr(asked, entity.VisibilityInternal)
}

// History returns the page q asks for of cargo id's history, in p's view (Q34).
func (s *Tracking) History(ctx context.Context, p entity.Principal, cargoID uuid.UUID, q HistoryListQuery) (HistoryPage, error) {
	if _, err := s.cargoes.Get(ctx, cargoScope(p), cargoID); err != nil {
		return HistoryPage{}, cargoStoreError(err)
	}
	rows, err := s.entries.History(ctx, database.HistoryQuery{
		CargoID: cargoID, AfterRecordedAt: q.AfterRecordedAt, AfterID: q.AfterID,
		CustomerOnly: !p.Role.Has(entity.PermInternalRead),
		Limit:        q.Limit + 1, // one more tells whether a next page exists
	})
	if err != nil {
		return HistoryPage{}, err
	}
	items, used := entity.ViewFor(rows, p, q.Limit)
	// A page that used every row it read may still hold fewer than Limit items, as positions at sea give
	// none in the customer view: a full read means more rows may follow.
	page := HistoryPage{Items: items, More: used < len(rows) || len(rows) == q.Limit+1}
	if used > 0 {
		page.LastAt, page.LastID = rows[used-1].RecordedAt, rows[used-1].ID
	}
	return page, nil
}
