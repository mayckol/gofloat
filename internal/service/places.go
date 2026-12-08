package service

import (
	"context"
	"encoding/base64"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/pkg/apperr"
)

type PlacesRepository interface {
	GetVisible(context.Context, entity.Principal, string, bool) (entity.Place, error)
	LockVisible(context.Context, entity.Principal, string) (entity.Place, error)
	ListVisible(context.Context, entity.Principal, entity.PlaceFilter) ([]entity.Place, error)
	Insert(context.Context, entity.NewPlace, uuid.UUID) (entity.Place, error)
	Lock(context.Context, string) (entity.Place, error)
	Update(context.Context, entity.Place, uuid.UUID) (entity.Place, error)
	SetActive(context.Context, string, int32, bool, uuid.UUID) (entity.Place, error)
}

type Places struct {
	repo PlacesRepository
	tx   database.TxManager
	keys entity.KeyStore
	now  func() time.Time
}

func NewPlaces(repo PlacesRepository, tx database.TxManager, keys entity.KeyStore, now func() time.Time) *Places {
	return &Places{repo: repo, tx: tx, keys: keys, now: now}
}

type PlaceListOptions struct {
	Kind            entity.PlaceKind
	IncludeInactive bool
	Cursor          string
	Limit           int // zero selects the default
}

type PlacePage struct {
	Data       []entity.Place
	NextCursor *string
}

func (s *Places) List(ctx context.Context, principal entity.Principal, opts PlaceListOptions) (PlacePage, error) {
	if !principal.Role.Has(entity.PermPlacesRead) {
		return PlacePage{}, apperr.ErrForbidden
	}
	filter, err := opts.filter()
	if err != nil {
		return PlacePage{}, err
	}
	places, err := s.repo.ListVisible(ctx, principal, filter)
	if err != nil {
		return PlacePage{}, err
	}
	page := PlacePage{Data: places}
	limit := int(filter.Limit) - 1
	if len(places) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(places[limit-1].Code))
		page.NextCursor = &cursor
		page.Data = places[:limit]
	}
	return page, nil
}

func (opts PlaceListOptions) filter() (entity.PlaceFilter, error) {
	limit := opts.Limit
	if limit == 0 {
		limit = 20
	}
	var fields []apperr.FieldError
	if limit < 1 || limit > 100 {
		fields = append(fields, apperr.FieldError{Field: "limit", Message: "must be between 1 and 100"})
	}
	if opts.Kind != "" && !opts.Kind.Valid() {
		fields = append(fields, apperr.FieldError{Field: "kind", Message: "must be seaport, airport, terminal, warehouse or depot"})
	}
	afterCode, valid := placeCursor(opts.Cursor)
	if !valid {
		fields = append(fields, apperr.FieldError{Field: "cursor", Message: "must be a valid places cursor"})
	}
	if len(fields) != 0 {
		return entity.PlaceFilter{}, &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "One or more fields are invalid.", Fields: fields}
	}
	return entity.PlaceFilter{
		Kind: opts.Kind, IncludeInactive: opts.IncludeInactive, AfterCode: afterCode, Limit: int32(limit + 1),
	}, nil
}

func placeCursor(cursor string) (string, bool) {
	if cursor == "" {
		return "", true
	}
	code, err := base64.RawURLEncoding.DecodeString(cursor)
	return string(code), err == nil && entity.ValidPlaceCode(string(code)) &&
		base64.RawURLEncoding.EncodeToString(code) == cursor
}

func (s *Places) Get(ctx context.Context, principal entity.Principal, code string, includeInactive bool) (entity.Place, error) {
	if !principal.Role.Has(entity.PermPlacesRead) {
		return entity.Place{}, apperr.ErrForbidden
	}
	place, err := s.repo.GetVisible(ctx, principal, code, includeInactive)
	return place, catalogError(err)
}

// LookupActive resolves catalog coordinates for a location using the caller's visibility.
func (s *Places) LookupActive(ctx context.Context, principal entity.Principal, code string) (entity.Place, error) {
	return s.lookupActive(ctx, principal, code, func(ctx context.Context, principal entity.Principal, code string) (entity.Place, error) {
		return s.repo.GetVisible(ctx, principal, code, true)
	})
}

// LookupActiveForWrite resolves a place inside the transaction that will save the
// location. The shared lock keeps the place active through the location write.
func (s *Places) LookupActiveForWrite(ctx context.Context, principal entity.Principal, code string) (entity.Place, error) {
	return s.lookupActive(ctx, principal, code, func(ctx context.Context, principal entity.Principal, code string) (entity.Place, error) {
		place, err := s.repo.LockVisible(ctx, principal, code)
		if err != nil {
			return entity.Place{}, err
		}
		if s.credentialExpired(principal) {
			return entity.Place{}, apperr.ErrUnauthenticated
		}
		return place, nil
	})
}

func (s *Places) lookupActive(ctx context.Context, principal entity.Principal, code string, lookup func(context.Context, entity.Principal, string) (entity.Place, error)) (entity.Place, error) {
	if !principal.Role.Has(entity.PermPlacesRead) {
		return entity.Place{}, apperr.ErrForbidden
	}
	place, err := lookup(ctx, principal, code)
	if errors.Is(err, database.ErrNotFound) {
		return entity.Place{}, &apperr.Error{Kind: apperr.ErrValidation, Code: "location.place_not_found", Detail: "Place not found."}
	}
	if err != nil {
		return entity.Place{}, err
	}
	if place.DeactivatedAt != nil {
		return entity.Place{}, &apperr.Error{Kind: apperr.ErrValidation, Code: "location.place_inactive", Detail: "Place is inactive."}
	}
	return place, nil
}

func (s *Places) Create(ctx context.Context, principal entity.Principal, in entity.NewPlace) (entity.Place, error) {
	if !principal.Role.Has(entity.PermPlacesWrite) {
		return entity.Place{}, apperr.ErrForbidden
	}
	if err := in.Validate(); err != nil {
		return entity.Place{}, err
	}
	if in.OwnerClientID == nil && in.Unlocode == nil {
		in.Unlocode = &in.Code
	}
	var result entity.Place
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		if err := s.authorizeWrite(principal); err != nil {
			return err
		}
		var err error
		result, err = s.repo.Insert(ctx, in, principal.ID)
		if err != nil {
			return err
		}
		return s.authorizeWrite(principal)
	})
	if err != nil {
		return entity.Place{}, catalogError(err)
	}
	return result, nil
}

func (s *Places) Patch(ctx context.Context, principal entity.Principal, code string, version int32, patch entity.PlacePatch) (entity.Place, error) {
	if !principal.Role.Has(entity.PermPlacesWrite) {
		return entity.Place{}, apperr.ErrForbidden
	}
	if err := patch.Validate(); err != nil {
		return entity.Place{}, err
	}
	return s.change(ctx, principal, code, version, func(ctx context.Context, current entity.Place) (entity.Place, error) {
		next := current
		next.Name = valueOr(patch.Name, current.Name)
		next.Kind = valueOr(patch.Kind, current.Kind)
		next.Latitude = valueOr(patch.Latitude, current.Latitude)
		next.Longitude = valueOr(patch.Longitude, current.Longitude)
		if next == current {
			return current, nil
		}
		return s.repo.Update(ctx, next, principal.ID)
	})
}

func (s *Places) Deactivate(ctx context.Context, principal entity.Principal, code string, version int32) (entity.Place, error) {
	return s.setActive(ctx, principal, code, version, false)
}

func (s *Places) Reactivate(ctx context.Context, principal entity.Principal, code string, version int32) (entity.Place, error) {
	return s.setActive(ctx, principal, code, version, true)
}

func (s *Places) setActive(ctx context.Context, principal entity.Principal, code string, version int32, active bool) (entity.Place, error) {
	if !principal.Role.Has(entity.PermPlacesWrite) {
		return entity.Place{}, apperr.ErrForbidden
	}
	return s.change(ctx, principal, code, version, func(ctx context.Context, current entity.Place) (entity.Place, error) {
		if (current.DeactivatedAt == nil) == active {
			return current, nil
		}
		return s.repo.SetActive(ctx, code, version, active, principal.ID)
	})
}

func (s *Places) change(ctx context.Context, principal entity.Principal, code string, version int32, apply func(context.Context, entity.Place) (entity.Place, error)) (entity.Place, error) {
	var result entity.Place
	err := s.tx.WithTx(ctx, func(ctx context.Context) error {
		current, err := s.repo.Lock(ctx, code)
		if err != nil {
			return err
		}
		if err := s.authorizeWrite(principal); err != nil {
			return err
		}
		if current.Version != version {
			return database.ErrVersionMismatch
		}
		result, err = apply(ctx, current)
		if err != nil {
			return err
		}
		return s.authorizeWrite(principal)
	})
	if err != nil {
		return entity.Place{}, catalogError(err)
	}
	return result, nil
}

func (s *Places) credentialExpired(principal entity.Principal) bool {
	return !principal.CredentialExpiresAt.IsZero() && !s.now().Before(principal.CredentialExpiresAt)
}

func (s *Places) authorizeWrite(principal entity.Principal) error {
	if s.credentialExpired(principal) {
		return apperr.ErrUnauthenticated
	}
	if principal.CredentialID == "" {
		return nil
	}
	if s.keys == nil {
		return apperr.ErrUnauthenticated
	}
	record, found, err := s.keys.Lookup(principal.CredentialID)
	if err != nil {
		return err
	}
	if !found || record.KeyID != principal.CredentialID || record.ClientID != principal.ID || !s.now().Before(record.ExpiresAt) {
		return apperr.ErrUnauthenticated
	}
	if !record.Role.Has(entity.PermPlacesWrite) {
		return apperr.ErrForbidden
	}
	return nil
}

func valueOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}

func catalogError(err error) error {
	switch {
	case errors.Is(err, database.ErrNotFound):
		return &apperr.Error{Kind: apperr.ErrNotFound, Code: "place.not_found", Detail: "Place not found."}
	case errors.Is(err, database.ErrVersionMismatch):
		return apperr.ErrPreconditionFailed
	case errors.Is(err, database.ErrPlaceCodeTaken):
		return &apperr.Error{Kind: apperr.ErrConflict, Code: "place.code_taken", Detail: "A place already uses this code."}
	case errors.Is(err, database.ErrPlaceNameTaken):
		return &apperr.Error{Kind: apperr.ErrConflict, Code: "place.name_taken", Detail: "An active place already uses this name."}
	case errors.Is(err, database.ErrPlaceOwnerNotFound):
		return &apperr.Error{Kind: apperr.ErrValidation, Code: "place.owner_not_found", Detail: "The owner client was not found."}
	default:
		return err
	}
}
