package service

import (
	"context"
	"errors"
	"time"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/pkg/apperr"
)

var (
	errFacilityNotFound = &apperr.Error{
		Kind: apperr.ErrNotFound, Code: "facility.not_found", Detail: "No facility has this code.",
	}
	errFacilityCodeTaken = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "facility.code_taken", Detail: "A facility already has this code.",
	}
	errFacilityNameTaken = &apperr.Error{
		Kind: apperr.ErrConflict, Code: "facility.name_taken", Detail: "An active facility already has this name.",
	}
	errFacilityOwnerNotFound = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The request body has invalid fields.",
		Fields: []apperr.FieldError{{Field: "owner_client_id", Message: "is not a known client"}},
	}
)

// Facilities reads and manages facilities. Who may see a facility is decided here, never in a handler.
type Facilities struct {
	store database.FacilityStore
	tx    database.TxManager
	now   func() time.Time
}

// NewFacilities returns the service on store, opening its transactions with tx and reading the time from now.
func NewFacilities(store database.FacilityStore, tx database.TxManager, now func() time.Time) *Facilities {
	return &Facilities{store: store, tx: tx, now: now}
}

// Get returns the facility with code. A facility p may not see is reported as not found, never as forbidden,
// so a client cannot learn that another client's private facility exists.
func (s *Facilities) Get(ctx context.Context, p entity.Principal, code string) (entity.Facility, error) {
	f, err := s.store.Get(ctx, code)
	if errors.Is(err, database.ErrNotFound) {
		return entity.Facility{}, errFacilityNotFound
	}
	if err != nil {
		return entity.Facility{}, err
	}
	if !f.VisibleTo(p) {
		return entity.Facility{}, errFacilityNotFound
	}
	return f, nil
}

// Create stores f as created by p, now.
func (s *Facilities) Create(ctx context.Context, p entity.Principal, f entity.Facility) (entity.Facility, error) {
	f.CreatedAt = s.now().UTC()
	f.CreatedBy = p.Name
	var created entity.Facility
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		var err error
		created, err = s.store.Insert(ctx, f)
		return err
	})
	if err != nil {
		return entity.Facility{}, facilityWriteError(err)
	}
	return created, nil
}

// facilityWriteError turns the repository's errors into the API's answers. Any other error stays as is (500).
func facilityWriteError(err error) error {
	switch {
	case database.IsConstraint(err, "facilities_pkey"):
		return errFacilityCodeTaken
	case database.IsConstraint(err, "facilities_active_name_key"):
		return errFacilityNameTaken
	case errors.Is(err, database.ErrFKViolation):
		return errFacilityOwnerNotFound
	}
	return err
}
