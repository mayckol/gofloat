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
		Kind: apperr.ErrValidation, Code: "facility.owner_not_found", Detail: "The owner is not a known client.",
		Fields: []apperr.FieldError{{Field: "owner_client_id", Message: "is not a known client"}},
	}
	errFacilityStale = &apperr.Error{
		Kind: apperr.ErrPreconditionFailed, Code: "precondition.failed",
		Detail: "The facility changed since it was read. Read it again and retry.",
	}
	errLocationFacilityNotFound = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "location.facility_not_found", Detail: "The location names an unknown facility.",
		Fields: []apperr.FieldError{{Field: "location.facility_code", Message: "is not a known facility"}},
	}
	errLocationFacilityInactive = &apperr.Error{
		Kind: apperr.ErrValidation, Code: "location.facility_inactive", Detail: "The location names a deactivated facility.",
		Fields: []apperr.FieldError{{Field: "location.facility_code", Message: "is deactivated"}},
	}
)

// FacilityListQuery is one page of GET /facilities: up to Limit facilities after the code AfterCode.
type FacilityListQuery struct {
	AfterCode       string
	Kind            string
	IncludeInactive bool
	Limit           int
}

// FacilityPage is one page of facilities. NextCode is the code to continue after, empty on the last page.
type FacilityPage struct {
	Facilities []entity.Facility
	NextCode   string
}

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

// List returns the page q asks for, of the facilities p may see.
func (s *Facilities) List(ctx context.Context, p entity.Principal, q FacilityListQuery) (FacilityPage, error) {
	query := database.FacilityQuery{
		AfterCode:       q.AfterCode,
		Kind:            q.Kind,
		IncludeInactive: q.IncludeInactive,
		Limit:           q.Limit + 1, // one more tells whether a next page exists
	}
	if !p.Role.Has(entity.PermInternalRead) {
		query.VisibleTo = &p.ID
	}
	facilities, err := s.store.List(ctx, query)
	if err != nil {
		return FacilityPage{}, err
	}
	if len(facilities) <= q.Limit {
		return FacilityPage{Facilities: facilities}, nil
	}
	page := facilities[:q.Limit]
	return FacilityPage{Facilities: page, NextCode: page[len(page)-1].Code}, nil
}

// Lookup returns the facility a new location names, for the waves that store locations. An unknown
// facility, or one p may not see, is location.facility_not_found; a deactivated one location.facility_inactive.
func (s *Facilities) Lookup(ctx context.Context, p entity.Principal, code string) (entity.Facility, error) {
	f, err := s.store.Get(ctx, code)
	return usableFacility(f, err, p, p)
}

// LockForOwner checks the facility for both principals and keeps it stable until the transaction ends.
func (s *Facilities) LockForOwner(ctx context.Context, p, owner entity.Principal, code string) (entity.Facility, error) {
	f, err := s.store.LockForShare(ctx, code)
	return usableFacility(f, err, p, owner)
}

func usableFacility(f entity.Facility, err error, p, owner entity.Principal) (entity.Facility, error) {
	if errors.Is(err, database.ErrNotFound) {
		return entity.Facility{}, errLocationFacilityNotFound
	}
	if err != nil {
		return entity.Facility{}, err
	}
	if !f.VisibleTo(p) || !f.VisibleTo(owner) {
		return entity.Facility{}, errLocationFacilityNotFound
	}
	if !f.Active() {
		return entity.Facility{}, errLocationFacilityInactive
	}
	return f, nil
}

// Create stores f as created by p, now.
func (s *Facilities) Create(ctx context.Context, p entity.Principal, f entity.Facility) (entity.Facility, error) {
	f.CreatedAt = s.now().UTC()
	f.CreatedBy = p.ID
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

// Edit applies c to the facility with code, if it is still at version.
func (s *Facilities) Edit(ctx context.Context, p entity.Principal, code string, version int64, c entity.FacilityChanges) (entity.Facility, error) {
	return s.change(ctx, p, code, version, func(f *entity.Facility) bool {
		f.Edit(c)
		return true
	})
}

// Deactivate deactivates the facility with code, if it is still at version. An inactive one comes back
// unchanged, whatever the version, so a retry after a lost answer gets 200 again.
func (s *Facilities) Deactivate(ctx context.Context, p entity.Principal, code string, version int64) (entity.Facility, error) {
	now := s.now().UTC()
	return s.change(ctx, p, code, version, func(f *entity.Facility) bool {
		return f.Deactivate(p.ID, now)
	})
}

// Reactivate reactivates the facility with code, if it is still at version. An active one comes back
// unchanged, whatever the version.
func (s *Facilities) Reactivate(ctx context.Context, p entity.Principal, code string, version int64) (entity.Facility, error) {
	return s.change(ctx, p, code, version, (*entity.Facility).Reactivate)
}

// change reads the facility with code in a transaction, applies apply and stores the result at the next
// version. When apply reports no change, the facility comes back as it is and nothing is written.
func (s *Facilities) change(ctx context.Context, p entity.Principal, code string, version int64, apply func(*entity.Facility) bool) (entity.Facility, error) {
	var changed entity.Facility
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		f, err := s.Get(ctx, p, code)
		if err != nil {
			return err
		}
		if !apply(&f) {
			changed = f
			return nil
		}
		if f.Version != version {
			return errFacilityStale
		}
		f.UpdatedAt, f.UpdatedBy = s.now().UTC(), p.ID
		changed, err = s.store.Update(ctx, f)
		return err
	})
	if err != nil {
		return entity.Facility{}, facilityWriteError(err)
	}
	return changed, nil
}

// facilityWriteError turns the repository's errors into the API's answers. Any other error stays as is.
func facilityWriteError(err error) error {
	switch {
	case database.IsConstraint(err, "facilities_pkey"):
		return errFacilityCodeTaken
	case database.IsConstraint(err, "facilities_active_name_key"):
		return errFacilityNameTaken
	case errors.Is(err, database.ErrFKViolation):
		return errFacilityOwnerNotFound
	case errors.Is(err, database.ErrVersionMismatch):
		return errFacilityStale
	}
	return err
}
