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
		Kind: apperr.ErrConflict, Code: "cargo.invalid_transition",
		Detail: "The cargo's status does not allow this change: pending goes to in_transit, in_transit to delivered, and only pending cargo can be cancelled.",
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

// FacilityLocker checks the facility a booking or a tracking report names and keeps it stable until the
// transaction ends. Facilities implements it.
type FacilityLocker interface {
	LockForOwner(ctx context.Context, actor, owner entity.Principal, code string) (entity.Facility, error)
}

// Cargoes manages bookings and serializes changes to active load using the vessel row locks. Every
// booking and status change writes its tracking entry, and every status change its outbox event, in
// the same transaction (FR-13).
type Cargoes struct {
	store      database.CargoStore
	vessels    database.VesselStore
	facilities FacilityLocker
	tracking   database.TrackingStore
	outbox     database.OutboxStore
	keys       database.IdempotencyStore
	tx         database.TxManager
	now        func() time.Time
}

// NewCargoes returns the booking service.
func NewCargoes(store database.CargoStore, vessels database.VesselStore, tracking database.TrackingStore, outbox database.OutboxStore,
	keys database.IdempotencyStore, facilities FacilityLocker, tx database.TxManager, now func() time.Time,
) *Cargoes {
	return &Cargoes{
		store: store, vessels: vessels, tracking: tracking, outbox: outbox, keys: keys, facilities: facilities, tx: tx, now: now,
	}
}

// Get finds one booking within p's scope.
func (s *Cargoes) Get(ctx context.Context, p entity.Principal, id uuid.UUID) (entity.Cargo, error) {
	c, err := s.store.Get(ctx, cargoScope(p), id)
	return c, cargoStoreError(err)
}

// List returns up to q.Limit bookings visible to p, in repository sort order.
func (s *Cargoes) List(ctx context.Context, p entity.Principal, q database.CargoQuery) (CargoPage, error) {
	limit := q.Limit
	q.Limit++ // Read one extra row to establish whether there is a next page.
	cargoes, err := s.store.List(ctx, cargoScope(p), q)
	if err != nil {
		return CargoPage{}, err
	}
	return CargoPage{Cargoes: cargoes[:min(limit, len(cargoes))], More: len(cargoes) > limit}, nil
}

// Book books b for p and returns answer of the new cargo. With a key, a retry of the same booking
// replays the first answer instead of booking again (Q16).
func (s *Cargoes) Book(ctx context.Context, p entity.Principal, b CargoBooking, key *entity.IdempotencyKey,
	answer func(entity.Cargo) (entity.Answer, error),
) (entity.Answer, error) {
	work := func(ctx context.Context) (entity.Cargo, error) { return s.book(ctx, p, b) }
	return once(ctx, s.tx, s.keys, s.now().UTC(), p, key, work, answer)
}

// book resolves both endpoints and makes a capacity reservation in the transaction that inserts it.
func (s *Cargoes) book(ctx context.Context, p entity.Principal, b CargoBooking) (entity.Cargo, error) {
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
		persisted, err = s.store.Insert(ctx, p.ID, c)
		if err != nil {
			return err
		}
		// The created entry takes the origin (Q35).
		return s.addEntry(ctx, p, persisted, entity.SourceCreated, &persisted.Origin)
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
				c.Description = valueOr(changes.Description, c.Description)
				return nil
			}
		}
		return errCargoNotEditable
	})
}

// ChangeStatus moves c forward (FR-12) and records the change in its history and the outbox (FR-13).
func (s *Cargoes) ChangeStatus(ctx context.Context, p entity.Principal, id uuid.UUID, version int64, status entity.CargoStatus) (entity.Cargo, error) {
	return s.change(ctx, p, id, version, func(_ context.Context, c *entity.Cargo) error {
		if !c.CanChangeStatusTo(status) {
			return errCargoInvalidTransition
		}
		c.Status = status
		return nil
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
		c, err := s.store.Lock(ctx, cargoScope(p), id)
		if err != nil {
			return cargoStoreError(err)
		}
		if c.Version != version {
			return errCargoStale
		}
		from := c.Status
		if err := apply(ctx, &c); err != nil {
			return err
		}
		c.UpdatedAt = s.now().UTC()
		persisted, err = s.store.Update(ctx, cargoScope(p), p.ID, c)
		if err != nil {
			return cargoStoreError(err)
		}
		if persisted.Status == from {
			return nil
		}
		return s.recordStatusChange(ctx, p, persisted, from)
	})
	if err != nil {
		return entity.Cargo{}, err
	}
	return persisted, nil
}

// recordStatusChange writes the status_change entry and the outbox event of c's move from from. The entry
// takes the destination on delivery (Q35) and otherwise the vessel's current location (A7).
func (s *Cargoes) recordStatusChange(ctx context.Context, p entity.Principal, c entity.Cargo, from entity.CargoStatus) error {
	location := &c.Destination
	if c.Status != entity.CargoStatusDelivered {
		v, err := s.vessels.Lock(ctx, c.VesselID)
		if err != nil {
			return err
		}
		location = v.Location
	}
	if err := s.addEntry(ctx, p, c, entity.SourceStatusChange, location); err != nil {
		return err
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("event id: %w", err)
	}
	return s.outbox.Insert(ctx, entity.StatusEvent{
		EventID: eventID, CargoID: c.ID, OldStatus: from, NewStatus: c.Status, OccurredAt: c.UpdatedAt,
	})
}

// addEntry writes an automatic entry of c, made by p's request: customers always see these (Q34).
func (s *Cargoes) addEntry(ctx context.Context, p entity.Principal, c entity.Cargo, source entity.TrackingSource, location *entity.Location) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("tracking entry id: %w", err)
	}
	return s.tracking.Insert(ctx, entity.TrackingEntry{
		ID: id, CargoID: c.ID, VesselID: c.VesselID, Location: location, StatusAtTime: c.Status,
		Source: source, Visibility: entity.VisibilityCustomer, RecordedAt: s.now().UTC(), CreatedBy: p.ID,
	})
}

func (s *Cargoes) editPending(ctx context.Context, p entity.Principal, c *entity.Cargo, changes CargoChanges) error {
	owner := entity.Principal{ID: c.OwnerClientID, Role: c.OwnerRole}
	if err := s.replaceEndpoints(ctx, p, owner, c, changes.Origin, changes.Destination); err != nil {
		return err
	}
	c.Description = valueOr(changes.Description, c.Description)
	if changes.VesselID == nil && changes.WeightTonnes == nil {
		return nil
	}
	target := valueOr(changes.VesselID, c.VesselID)
	v, err := s.lockTransfer(ctx, c.VesselID, target)
	if err != nil {
		return err
	}
	weight := valueOr(changes.WeightTonnes, c.WeightTonnes)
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
			location = entity.NewLocation(valueOr(location.Latitude, facility.Latitude),
				valueOr(location.Longitude, facility.Longitude), &facility.Code, nil)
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

// valueOr is *change, or current when change is nil.
func valueOr[T any](change *T, current T) T {
	if change == nil {
		return current
	}
	return *change
}

// cargoScope is the owner whose cargo p may see and change (Q28): its own, or every client's
// (nil) with cargoes:all.
func cargoScope(p entity.Principal) *uuid.UUID {
	if p.Role.Has(entity.PermCargoesAll) {
		return nil
	}
	return &p.ID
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
