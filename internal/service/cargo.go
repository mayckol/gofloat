package service

import (
	"bytes"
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
	errCargoNotFound = &apperr.Error{
		Kind: apperr.ErrNotFound, Code: "cargo.not_found", Detail: "No cargo has this id.",
	}
	errCargoStale = &apperr.Error{
		Kind: apperr.ErrPreconditionFailed, Code: "precondition.failed",
		Detail: "The cargo changed since it was read. Read it again and retry.",
	}
	errCargoNotEditable = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "cargo.not_editable", Detail: "The requested edit is not allowed in this cargo state.",
	}
	errCargoInvalidTransition = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "cargo.invalid_transition", Detail: "Only pending cargo can be cancelled.",
	}
	errCargoVesselNotFound = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "cargo.vessel_not_found", Detail: "No vessel has this id.",
		Fields: []apperr.FieldError{{Field: "vessel_id", Message: "does not name an existing vessel"}},
	}
	errCargoVesselDeleted = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "vessel.deleted", Detail: "The vessel was deleted and cannot receive cargo.",
		Fields: []apperr.FieldError{{Field: "vessel_id", Message: "names a deleted vessel"}},
	}
	errCargoOverCapacity = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "vessel.over_capacity", Detail: "The vessel has insufficient capacity for this cargo.",
		Fields: []apperr.FieldError{{Field: "weight_tonnes", Message: "exceeds the vessel's available capacity"}},
	}
)

// CargoBooking holds the fields a client supplies for a new booking.
type CargoBooking struct {
	Description  string
	WeightTonnes float64
	VesselID     uuid.UUID
	Origin       entity.Location
	Destination  entity.Location
}

// CargoChanges holds the permitted input fields for an edit. Nil leaves a field unchanged.
type CargoChanges struct {
	Description  *string
	WeightTonnes *float64
	VesselID     *uuid.UUID
	Origin       *entity.Location
	Destination  *entity.Location
}

// CargoPage contains the visible cargoes and whether the caller can continue after the last row.
type CargoPage struct {
	Cargoes []entity.Cargo
	More    bool
}

type cargoFacilityLookup interface {
	LockForOwner(ctx context.Context, actor, owner entity.Principal, code string) (entity.Facility, error)
}

// Cargoes manages bookings and serializes changes to active load using the vessel row locks.
type Cargoes struct {
	store      database.CargoStore
	vessels    database.VesselStore
	facilities cargoFacilityLookup
	tx         database.TxManager
	keys       entity.KeyStore
	now        func() time.Time
}

// NewCargoes returns the booking service.
func NewCargoes(store database.CargoStore, vessels database.VesselStore, facilities cargoFacilityLookup, tx database.TxManager, keys entity.KeyStore, now func() time.Time) *Cargoes {
	return &Cargoes{store: store, vessels: vessels, facilities: facilities, tx: tx, keys: keys, now: now}
}

// Get finds one booking within p's scope.
func (s *Cargoes) Get(ctx context.Context, p entity.Principal, id uuid.UUID) (entity.Cargo, error) {
	c, err := s.store.Get(ctx, p, id)
	if err != nil {
		return c, cargoStoreError(err)
	}
	if err := checkCredential(s.keys, p, s.now()); err != nil {
		return entity.Cargo{}, err
	}
	return c, nil
}

// List returns up to q.Limit bookings visible to p, in repository sort order.
func (s *Cargoes) List(ctx context.Context, p entity.Principal, q database.CargoQuery) (CargoPage, error) {
	limit := q.Limit
	q.Limit++ // Read one extra row to establish whether there is a next page.
	cargoes, err := s.store.List(ctx, p, q)
	if err != nil {
		return CargoPage{}, err
	}
	if err := checkCredential(s.keys, p, s.now()); err != nil {
		return CargoPage{}, err
	}
	return CargoPage{Cargoes: cargoes[:min(limit, len(cargoes))], More: len(cargoes) > limit}, nil
}

// Book resolves both endpoints and makes a capacity reservation in the transaction that inserts it.
func (s *Cargoes) Book(ctx context.Context, p entity.Principal, b CargoBooking) (entity.Cargo, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return entity.Cargo{}, fmt.Errorf("cargo id: %w", err)
	}
	c := entity.Cargo{
		ID: id, Description: b.Description, WeightTonnes: b.WeightTonnes, VesselID: b.VesselID,
		CreatedAt: s.now().UTC(),
	}
	var persisted entity.Cargo
	err = s.tx.WithTx(ctx, func(ctx context.Context) error {
		if err := s.replaceEndpoints(ctx, p, p, &c, &b.Origin, &b.Destination); err != nil {
			return err
		}
		v, err := s.lockVessel(ctx, c.VesselID)
		if err != nil {
			return err
		}
		if err := s.checkCapacity(ctx, v, c.WeightTonnes, nil); err != nil {
			return err
		}
		if err := checkCredential(s.keys, p, s.now()); err != nil {
			return err
		}
		persisted, err = s.store.Insert(ctx, p, c)
		if err != nil {
			return err
		}
		return checkCredential(s.keys, p, s.now())
	})
	if err != nil {
		return entity.Cargo{}, err
	}
	return persisted, nil
}

// Edit applies the requested changes when the state and version permit them.
func (s *Cargoes) Edit(ctx context.Context, p entity.Principal, id uuid.UUID, version int64, changes CargoChanges) (entity.Cargo, error) {
	return s.change(ctx, p, id, version, func(ctx context.Context, c *entity.Cargo) error {
		switch c.Status {
		case entity.CargoStatusPending:
			return s.editPending(ctx, p, c, changes)
		case entity.CargoStatusInTransit:
			if changes.WeightTonnes == nil && changes.VesselID == nil && changes.Origin == nil && changes.Destination == nil {
				c.Description = cargoValue(changes.Description, c.Description)
				return nil
			}
		}
		return errCargoNotEditable
	})
}

// Cancel closes a pending booking and releases its load at commit.
func (s *Cargoes) Cancel(ctx context.Context, p entity.Principal, id uuid.UUID, version int64) (entity.Cargo, error) {
	return s.change(ctx, p, id, version, func(ctx context.Context, c *entity.Cargo) error {
		if c.Status != entity.CargoStatusPending {
			return errCargoInvalidTransition
		}
		if _, err := s.lockVessel(ctx, c.VesselID); err != nil {
			return err
		}
		c.Status = entity.CargoStatusCancelled
		return nil
	})
}

func (s *Cargoes) change(ctx context.Context, p entity.Principal, id uuid.UUID, version int64, apply func(context.Context, *entity.Cargo) error) (entity.Cargo, error) {
	var persisted entity.Cargo
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		c, err := s.store.Lock(ctx, p, id)
		if err != nil {
			return cargoStoreError(err)
		}
		if err := checkCredential(s.keys, p, s.now()); err != nil {
			return err
		}
		if c.Version != version {
			return errCargoStale
		}
		if err := apply(ctx, &c); err != nil {
			return err
		}
		c.UpdatedAt = s.now().UTC()
		if err := checkCredential(s.keys, p, c.UpdatedAt); err != nil {
			return err
		}
		persisted, err = s.store.Update(ctx, p, c)
		if err != nil {
			return cargoStoreError(err)
		}
		return checkCredential(s.keys, p, s.now())
	})
	if err != nil {
		return entity.Cargo{}, err
	}
	return persisted, nil
}

func (s *Cargoes) editPending(ctx context.Context, p entity.Principal, c *entity.Cargo, changes CargoChanges) error {
	owner := entity.Principal{ID: c.OwnerClientID, Role: c.OwnerRole}
	if err := s.replaceEndpoints(ctx, p, owner, c, changes.Origin, changes.Destination); err != nil {
		return err
	}
	c.Description = cargoValue(changes.Description, c.Description)
	if changes.VesselID == nil && changes.WeightTonnes == nil {
		return nil
	}
	target := cargoValue(changes.VesselID, c.VesselID)
	v, err := s.lockTransfer(ctx, c.VesselID, target)
	if err != nil {
		return err
	}
	weight := cargoValue(changes.WeightTonnes, c.WeightTonnes)
	if err := s.checkCapacity(ctx, v, weight, &c.ID); err != nil {
		return err
	}
	c.VesselID, c.WeightTonnes = target, weight
	return nil
}

func (s *Cargoes) replaceEndpoints(ctx context.Context, p, owner entity.Principal, c *entity.Cargo, origin, destination *entity.Location) error {
	endpoints := []struct {
		field string
		input *entity.Location
		saved *entity.Location
	}{
		{"origin", origin, &c.Origin},
		{"destination", destination, &c.Destination},
	}
	// Lock distinct facilities in code order, even when two edits swap their endpoints.
	if cargoFacilityCode(origin) > cargoFacilityCode(destination) {
		endpoints[0], endpoints[1] = endpoints[1], endpoints[0]
	}
	var facility *entity.Facility
	for _, endpoint := range endpoints {
		if endpoint.input == nil {
			continue
		}
		location := *endpoint.input
		if location.FacilityCode != nil {
			if facility == nil || facility.Code != *location.FacilityCode {
				row, err := s.facilities.LockForOwner(ctx, p, owner, *location.FacilityCode)
				if err != nil {
					return cargoEndpointError(endpoint.field, err)
				}
				facility = &row
			}
			location = entity.NewLocation(cargoValue(location.Latitude, facility.Latitude),
				cargoValue(location.Longitude, facility.Longitude), &facility.Code, nil)
		}
		*endpoint.saved = location
	}
	return nil
}

func cargoFacilityCode(location *entity.Location) string {
	if location == nil || location.FacilityCode == nil {
		return ""
	}
	return *location.FacilityCode
}

func (s *Cargoes) lockVessel(ctx context.Context, id uuid.UUID) (entity.Vessel, error) {
	v, err := s.vessels.Lock(ctx, id)
	switch {
	case errors.Is(err, database.ErrNotFound):
		return entity.Vessel{}, errCargoVesselNotFound
	case err != nil:
		return entity.Vessel{}, err
	case v.Deleted():
		return entity.Vessel{}, errCargoVesselDeleted
	}
	return v, nil
}

// lockTransfer returns the target after locking the affected vessel rows in UUID order.
func (s *Cargoes) lockTransfer(ctx context.Context, source, target uuid.UUID) (entity.Vessel, error) {
	if source == target {
		return s.lockVessel(ctx, target)
	}
	if bytes.Compare(source[:], target[:]) < 0 {
		if _, err := s.lockVessel(ctx, source); err != nil {
			return entity.Vessel{}, err
		}
		return s.lockVessel(ctx, target)
	}
	v, err := s.lockVessel(ctx, target)
	if err != nil {
		return entity.Vessel{}, err
	}
	_, err = s.lockVessel(ctx, source)
	return v, err
}

func (s *Cargoes) checkCapacity(ctx context.Context, v entity.Vessel, weight float64, exclude *uuid.UUID) error {
	load, err := s.vessels.ActiveLoad(ctx, v.ID, exclude)
	if err != nil {
		return err
	}
	// Input and stored values are constrained to three decimals. Compare their exact thousandths.
	if load+int64(math.Round(weight*1000)) > int64(math.Round(v.CapacityTonnes*1000)) {
		return errCargoOverCapacity
	}
	return nil
}

func cargoValue[T any](change *T, current T) T {
	if change == nil {
		return current
	}
	return *change
}

func cargoStoreError(err error) error {
	switch {
	case errors.Is(err, database.ErrNotFound):
		return errCargoNotFound
	case errors.Is(err, database.ErrVersionMismatch):
		return errCargoStale
	}
	return err
}

func cargoEndpointError(field string, err error) error {
	var locationErr *apperr.Error
	switch {
	case errors.Is(err, errLocationFacilityNotFound):
		locationErr = errLocationFacilityNotFound
	case errors.Is(err, errLocationFacilityInactive):
		locationErr = errLocationFacilityInactive
	default:
		return err
	}
	problem := *locationErr
	problem.Fields = []apperr.FieldError{{Field: field + ".facility_code", Message: locationErr.Fields[0].Message}}
	return &problem
}
