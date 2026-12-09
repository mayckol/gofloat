package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/pkg/apperr"
)

var (
	errVesselNotFound = &apperr.Error{
		Kind: apperr.ErrNotFound, Code: "vessel.not_found", Detail: "No vessel has this id.",
	}
	errVesselNameTaken = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "vessel.name_taken", Detail: "A vessel in service already has this name.",
	}
	errVesselDeleted = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "vessel.deleted", Detail: "The vessel was deleted and takes no more changes.",
	}
	errVesselCapacityBelowLoad = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "vessel.capacity_below_load", Detail: "The proposed capacity is below the vessel's active cargo load.",
	}
	errVesselHasActiveCargo = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "vessel.has_active_cargo", Detail: "A vessel with active cargo cannot be deleted.",
	}
	errVesselStale = &apperr.Error{
		Kind: apperr.ErrPreconditionFailed, Code: "precondition.failed",
		Detail: "The vessel changed since it was read. Read it again and retry.",
	}
	errPositionNotFound = &apperr.Error{
		Kind: apperr.ErrNotFound, Code: "position.not_found", Detail: "The vessel has no position with this id.",
	}
	errPositionAlreadyCorrected = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "position.already_corrected", Detail: "The position was corrected already.",
	}
)

// FacilityLookup finds the facility a new location names. Facilities implements it.
type FacilityLookup interface {
	Lookup(ctx context.Context, p entity.Principal, code string) (entity.Facility, error)
}

// VesselListQuery is one page of GET /vessels: up to Limit vessels after the vessel (AfterCreatedAt, AfterID),
// newest first. A zero AfterCreatedAt starts at the newest.
type VesselListQuery struct {
	AfterCreatedAt time.Time
	AfterID        uuid.UUID
	IncludeDeleted bool
	Limit          int
}

// VesselPage is one page of vessels, as the caller may see them. More reports a next page.
type VesselPage struct {
	Vessels []entity.Vessel
	More    bool
}

// Vessels registers ships, moves them and keeps their position log. Every vessel it returns is already
// in the view of the caller (Q34), so no handler can show what the caller may not see.
type Vessels struct {
	store      database.VesselStore
	facilities FacilityLookup
	tx         database.TxManager
	keys       entity.KeyStore
	now        func() time.Time
}

// NewVessels returns the service on store.
func NewVessels(store database.VesselStore, facilities FacilityLookup, tx database.TxManager, keys entity.KeyStore, now func() time.Time) *Vessels {
	return &Vessels{store: store, facilities: facilities, tx: tx, keys: keys, now: now}
}

// Get returns the vessel with id, deleted or not.
func (s *Vessels) Get(ctx context.Context, p entity.Principal, id uuid.UUID) (entity.Vessel, error) {
	v, err := s.store.Get(ctx, id)
	if errors.Is(err, database.ErrNotFound) {
		return entity.Vessel{}, errVesselNotFound
	}
	if err != nil {
		return entity.Vessel{}, err
	}
	return v.ViewFor(p), nil
}

// List returns the page q asks for.
func (s *Vessels) List(ctx context.Context, p entity.Principal, q VesselListQuery) (VesselPage, error) {
	vessels, err := s.store.List(ctx, database.VesselQuery{
		AfterCreatedAt: q.AfterCreatedAt,
		AfterID:        q.AfterID,
		IncludeDeleted: q.IncludeDeleted,
		Limit:          q.Limit + 1, // one more tells whether a next page exists
	})
	if err != nil {
		return VesselPage{}, err
	}
	page := VesselPage{More: len(vessels) > q.Limit}
	vessels = vessels[:min(len(vessels), q.Limit)]
	for i := range vessels {
		vessels[i] = vessels[i].ViewFor(p)
	}
	page.Vessels = vessels
	return page, nil
}

// Create registers a vessel and, when a location is given, its first position, in one transaction (UC-01).
func (s *Vessels) Create(ctx context.Context, p entity.Principal, name string, capacityTonnes float64, location *entity.Location) (entity.Vessel, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return entity.Vessel{}, fmt.Errorf("vessel id: %w", err)
	}
	now := s.now().UTC()
	v := entity.Vessel{ID: id, Name: name, CapacityTonnes: capacityTonnes, CreatedAt: now, CreatedBy: p.ID}
	if location != nil {
		resolved, err := s.resolve(ctx, p, *location)
		if err != nil {
			return entity.Vessel{}, err
		}
		v.Location = &resolved
	}
	err = s.tx.WithTx(ctx, func(ctx context.Context) error {
		if err := s.store.Insert(ctx, v); err != nil {
			return err
		}
		return s.appendPosition(ctx, p, v)
	})
	if err != nil {
		return entity.Vessel{}, vesselWriteError(err)
	}
	return s.Get(ctx, p, id)
}

// Edit changes the name or capacity of the vessel id, if it is still at version (UC-02).
func (s *Vessels) Edit(ctx context.Context, p entity.Principal, id uuid.UUID, version int64, c entity.VesselChanges) (entity.Vessel, error) {
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		v, err := s.lockInService(ctx, id)
		if err != nil {
			return err
		}
		if err := checkWriteCredential(s.keys, p, s.now()); err != nil {
			return err
		}
		if v.Version != version {
			return errVesselStale
		}
		if c.CapacityTonnes != nil && *c.CapacityTonnes < v.CapacityTonnes {
			load, err := s.store.ActiveLoad(ctx, id, nil)
			if err != nil {
				return err
			}
			if int64(math.Round(*c.CapacityTonnes*1000)) < load {
				return errVesselCapacityBelowLoad
			}
		}
		v.Edit(c)
		if err := s.save(ctx, p, v); err != nil {
			return err
		}
		return checkWriteCredential(s.keys, p, s.now())
	})
	if err != nil {
		return entity.Vessel{}, vesselWriteError(err)
	}
	return s.Get(ctx, p, id)
}

// MoveTo sets the location of the vessel id and appends it to the position log (UC-12). A report of the
// location the vessel already has changes nothing, whatever the version, so a re-sent PUT is safe.
// version is checked only when the client sent If-Match (Q24).
func (s *Vessels) MoveTo(ctx context.Context, p entity.Principal, id uuid.UUID, version *int64, location entity.Location) (entity.Vessel, error) {
	resolved, err := s.resolve(ctx, p, location)
	if err != nil {
		return entity.Vessel{}, err
	}
	err = s.tx.WithTx(ctx, func(ctx context.Context) error {
		v, err := s.lockInService(ctx, id)
		if err != nil {
			return err
		}
		if !v.MoveTo(resolved) {
			return nil
		}
		if version != nil && *version != v.Version {
			return errVesselStale
		}
		if err := s.save(ctx, p, v); err != nil {
			return err
		}
		return s.appendPosition(ctx, p, v)
	})
	if err != nil {
		return entity.Vessel{}, vesselWriteError(err)
	}
	return s.Get(ctx, p, id)
}

// Delete soft-deletes the vessel id, if it is still at version (UC-03, A3). Deleting it again is 404,
// except the same DELETE sent again by the client that deleted it, which succeeds again.
func (s *Vessels) Delete(ctx context.Context, p entity.Principal, id uuid.UUID, version int64) error {
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		v, err := s.lock(ctx, id)
		if err != nil {
			return err
		}
		if err := checkWriteCredential(s.keys, p, s.now()); err != nil {
			return err
		}
		if v.Deleted() {
			if v.DeletedFrom(p.ID, version) {
				return nil
			}
			return errVesselNotFound
		}
		if v.Version != version {
			return errVesselStale
		}
		load, err := s.store.ActiveLoad(ctx, id, nil)
		if err != nil {
			return err
		}
		if load > 0 {
			return errVesselHasActiveCargo
		}
		v.Delete(p.ID, s.now().UTC())
		if err := s.save(ctx, p, v); err != nil {
			return err
		}
		return checkWriteCredential(s.keys, p, s.now())
	})
	return vesselWriteError(err)
}

// CorrectPosition adds a position that fixes the wrong one positionID, with the reason in note (UC-14).
// When the wrong one was the vessel's latest position, the vessel moves to the corrected location.
func (s *Vessels) CorrectPosition(ctx context.Context, p entity.Principal, vesselID, positionID uuid.UUID, location entity.Location, note string) (entity.VesselPosition, error) {
	resolved, err := s.resolve(ctx, p, location)
	if err != nil {
		return entity.VesselPosition{}, err
	}
	var correction entity.VesselPosition
	err = s.tx.WithTx(ctx, func(ctx context.Context) error {
		v, err := s.lockInService(ctx, vesselID)
		if err != nil {
			return err
		}
		latest, err := s.store.LatestPosition(ctx, vesselID)
		if errors.Is(err, database.ErrNotFound) {
			return errPositionNotFound
		}
		if err != nil {
			return err
		}
		if _, err := s.store.Position(ctx, vesselID, positionID); err != nil {
			return positionReadError(err)
		}
		v.Location = &resolved
		correction, err = s.newPosition(p, v, &positionID, &note)
		if err != nil {
			return err
		}
		if err := s.store.InsertPosition(ctx, correction); err != nil {
			return err
		}
		if latest.ID != positionID {
			return nil
		}
		return s.save(ctx, p, v)
	})
	if err != nil {
		return entity.VesselPosition{}, vesselWriteError(err)
	}
	correction.Location = correction.Location.ViewFor(p)
	return correction, nil
}

// resolve turns the location a client sent into the one to store (A6): a facility must be one the client
// may use, and a facility-only location takes the facility's coordinates.
func (s *Vessels) resolve(ctx context.Context, p entity.Principal, sent entity.Location) (entity.Location, error) {
	if sent.FacilityCode == nil {
		return entity.NewLocation(*sent.Latitude, *sent.Longitude, nil, nil), nil
	}
	f, err := s.facilities.Lookup(ctx, p, *sent.FacilityCode)
	if err != nil {
		return entity.Location{}, err
	}
	if sent.Latitude == nil {
		return entity.NewLocation(f.Latitude, f.Longitude, &f.Code, f.OwnerClientID), nil
	}
	return entity.NewLocation(*sent.Latitude, *sent.Longitude, &f.Code, f.OwnerClientID), nil
}

// lock reads the vessel id for a write and holds its row until the transaction ends.
func (s *Vessels) lock(ctx context.Context, id uuid.UUID) (entity.Vessel, error) {
	v, err := s.store.Lock(ctx, id)
	if errors.Is(err, database.ErrNotFound) {
		return entity.Vessel{}, errVesselNotFound
	}
	return v, err
}

// lockInService is lock for a change only a vessel in service takes: a deleted one is vessel.deleted (A3).
func (s *Vessels) lockInService(ctx context.Context, id uuid.UUID) (entity.Vessel, error) {
	v, err := s.lock(ctx, id)
	if err == nil && v.Deleted() {
		return entity.Vessel{}, errVesselDeleted
	}
	return v, err
}

// save writes v as changed by p now.
func (s *Vessels) save(ctx context.Context, p entity.Principal, v entity.Vessel) error {
	v.UpdatedAt, v.UpdatedBy = s.now().UTC(), p.ID
	return s.store.Update(ctx, v)
}

// appendPosition adds the current location of v to its log. A vessel with no location adds nothing.
func (s *Vessels) appendPosition(ctx context.Context, p entity.Principal, v entity.Vessel) error {
	if v.Location == nil {
		return nil
	}
	position, err := s.newPosition(p, v, nil, nil)
	if err != nil {
		return err
	}
	return s.store.InsertPosition(ctx, position)
}

func (s *Vessels) newPosition(p entity.Principal, v entity.Vessel, correctsID *uuid.UUID, note *string) (entity.VesselPosition, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return entity.VesselPosition{}, fmt.Errorf("position id: %w", err)
	}
	return entity.VesselPosition{
		ID:         id,
		VesselID:   v.ID,
		Location:   *v.Location,
		RecordedAt: s.now().UTC(),
		CorrectsID: correctsID,
		Note:       note,
		CreatedBy:  p.ID,
	}, nil
}

func positionReadError(err error) error {
	if errors.Is(err, database.ErrNotFound) {
		return errPositionNotFound
	}
	return err
}

// vesselWriteError turns the repository's errors into the API's answers. Any other error stays as is.
func vesselWriteError(err error) error {
	switch {
	case database.IsConstraint(err, "vessels_active_name_key"):
		return errVesselNameTaken
	case database.IsConstraint(err, "vessel_positions_corrects_id_key"):
		return errPositionAlreadyCorrected
	}
	return err
}
