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

type LogisticsSitesRepository interface {
	GetVisible(context.Context, entity.Principal, string, bool) (entity.LogisticsSite, error)
	LockVisible(context.Context, entity.Principal, string) (entity.LogisticsSite, error)
	ListVisible(context.Context, entity.Principal, entity.LogisticsSiteFilter) ([]entity.LogisticsSite, error)
	Insert(context.Context, entity.NewLogisticsSite, uuid.UUID) (entity.LogisticsSite, error)
	Lock(context.Context, string) (entity.LogisticsSite, error)
	Update(context.Context, entity.LogisticsSite, uuid.UUID) (entity.LogisticsSite, error)
	SetActive(context.Context, string, int32, bool, uuid.UUID) (entity.LogisticsSite, error)
}

type LogisticsSites struct {
	repo LogisticsSitesRepository
	tx   database.TxManager
	keys entity.KeyStore
	now  func() time.Time
}

func NewLogisticsSites(repo LogisticsSitesRepository, tx database.TxManager, keys entity.KeyStore, now func() time.Time) *LogisticsSites {
	return &LogisticsSites{repo: repo, tx: tx, keys: keys, now: now}
}

type LogisticsSiteListOptions struct {
	Kind            entity.LogisticsSiteKind
	IncludeInactive bool
	Cursor          string
	Limit           int // zero selects the default
}

type LogisticsSitePage struct {
	Data       []entity.LogisticsSite
	NextCursor *string
}

func (s *LogisticsSites) List(ctx context.Context, principal entity.Principal, opts LogisticsSiteListOptions) (LogisticsSitePage, error) {
	if !principal.Role.Has(entity.PermLogisticsSitesRead) {
		return LogisticsSitePage{}, apperr.ErrForbidden
	}
	filter, err := opts.filter()
	if err != nil {
		return LogisticsSitePage{}, err
	}
	sites, err := s.repo.ListVisible(ctx, principal, filter)
	if err != nil {
		return LogisticsSitePage{}, err
	}
	page := LogisticsSitePage{Data: sites}
	limit := int(filter.Limit) - 1
	if len(sites) > limit {
		cursor := base64.RawURLEncoding.EncodeToString([]byte(sites[limit-1].Code))
		page.NextCursor = &cursor
		page.Data = sites[:limit]
	}
	return page, nil
}

func (opts LogisticsSiteListOptions) filter() (entity.LogisticsSiteFilter, error) {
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
	afterCode, valid := logisticsSiteCursor(opts.Cursor)
	if !valid {
		fields = append(fields, apperr.FieldError{Field: "cursor", Message: "must be a valid catalog cursor"})
	}
	if len(fields) != 0 {
		return entity.LogisticsSiteFilter{}, &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "One or more fields are invalid.", Fields: fields}
	}
	return entity.LogisticsSiteFilter{
		Kind: opts.Kind, IncludeInactive: opts.IncludeInactive, AfterCode: afterCode, Limit: int32(limit + 1),
	}, nil
}

func logisticsSiteCursor(cursor string) (string, bool) {
	if cursor == "" {
		return "", true
	}
	code, err := base64.RawURLEncoding.DecodeString(cursor)
	return string(code), err == nil && entity.ValidLogisticsSiteCode(string(code)) &&
		base64.RawURLEncoding.EncodeToString(code) == cursor
}

func (s *LogisticsSites) Get(ctx context.Context, principal entity.Principal, code string, includeInactive bool) (entity.LogisticsSite, error) {
	if !principal.Role.Has(entity.PermLogisticsSitesRead) {
		return entity.LogisticsSite{}, apperr.ErrForbidden
	}
	site, err := s.repo.GetVisible(ctx, principal, code, includeInactive)
	return site, catalogError(err)
}

// LookupActive resolves catalog coordinates for a location using the caller's visibility.
func (s *LogisticsSites) LookupActive(ctx context.Context, principal entity.Principal, code string) (entity.LogisticsSite, error) {
	return s.lookupActive(ctx, principal, code, func(ctx context.Context, principal entity.Principal, code string) (entity.LogisticsSite, error) {
		return s.repo.GetVisible(ctx, principal, code, true)
	})
}

// LookupActiveForWrite resolves a logistics site inside the transaction that will save the
// location. The shared lock keeps the site active through the location write.
func (s *LogisticsSites) LookupActiveForWrite(ctx context.Context, principal entity.Principal, code string) (entity.LogisticsSite, error) {
	return s.lookupActive(ctx, principal, code, func(ctx context.Context, principal entity.Principal, code string) (entity.LogisticsSite, error) {
		site, err := s.repo.LockVisible(ctx, principal, code)
		if err != nil {
			return entity.LogisticsSite{}, err
		}
		if s.credentialExpired(principal) {
			return entity.LogisticsSite{}, apperr.ErrUnauthenticated
		}
		return site, nil
	})
}

func (s *LogisticsSites) lookupActive(ctx context.Context, principal entity.Principal, code string, lookup func(context.Context, entity.Principal, string) (entity.LogisticsSite, error)) (entity.LogisticsSite, error) {
	if !principal.Role.Has(entity.PermLogisticsSitesRead) {
		return entity.LogisticsSite{}, apperr.ErrForbidden
	}
	site, err := lookup(ctx, principal, code)
	if errors.Is(err, database.ErrNotFound) {
		return entity.LogisticsSite{}, &apperr.Error{Kind: apperr.ErrValidation, Code: "location.logistics_site_not_found", Detail: "Logistics site not found."}
	}
	if err != nil {
		return entity.LogisticsSite{}, err
	}
	if site.DeactivatedAt != nil {
		return entity.LogisticsSite{}, &apperr.Error{Kind: apperr.ErrValidation, Code: "location.logistics_site_inactive", Detail: "Logistics site is inactive."}
	}
	return site, nil
}

func (s *LogisticsSites) Create(ctx context.Context, principal entity.Principal, in entity.NewLogisticsSite) (entity.LogisticsSite, error) {
	if !principal.Role.Has(entity.PermLogisticsSitesWrite) {
		return entity.LogisticsSite{}, apperr.ErrForbidden
	}
	if err := in.Validate(); err != nil {
		return entity.LogisticsSite{}, err
	}
	if in.OwnerClientID == nil && in.Unlocode == nil {
		in.Unlocode = &in.Code
	}
	var result entity.LogisticsSite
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
		return entity.LogisticsSite{}, catalogError(err)
	}
	return result, nil
}

func (s *LogisticsSites) Patch(ctx context.Context, principal entity.Principal, code string, version int32, patch entity.LogisticsSitePatch) (entity.LogisticsSite, error) {
	if !principal.Role.Has(entity.PermLogisticsSitesWrite) {
		return entity.LogisticsSite{}, apperr.ErrForbidden
	}
	if err := patch.Validate(); err != nil {
		return entity.LogisticsSite{}, err
	}
	return s.change(ctx, principal, code, version, func(ctx context.Context, current entity.LogisticsSite) (entity.LogisticsSite, error) {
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

func (s *LogisticsSites) Deactivate(ctx context.Context, principal entity.Principal, code string, version int32) (entity.LogisticsSite, error) {
	return s.setActive(ctx, principal, code, version, false)
}

func (s *LogisticsSites) Reactivate(ctx context.Context, principal entity.Principal, code string, version int32) (entity.LogisticsSite, error) {
	return s.setActive(ctx, principal, code, version, true)
}

func (s *LogisticsSites) setActive(ctx context.Context, principal entity.Principal, code string, version int32, active bool) (entity.LogisticsSite, error) {
	if !principal.Role.Has(entity.PermLogisticsSitesWrite) {
		return entity.LogisticsSite{}, apperr.ErrForbidden
	}
	return s.change(ctx, principal, code, version, func(ctx context.Context, current entity.LogisticsSite) (entity.LogisticsSite, error) {
		if (current.DeactivatedAt == nil) == active {
			return current, nil
		}
		return s.repo.SetActive(ctx, code, version, active, principal.ID)
	})
}

func (s *LogisticsSites) change(ctx context.Context, principal entity.Principal, code string, version int32, apply func(context.Context, entity.LogisticsSite) (entity.LogisticsSite, error)) (entity.LogisticsSite, error) {
	var result entity.LogisticsSite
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
		return entity.LogisticsSite{}, catalogError(err)
	}
	return result, nil
}

func (s *LogisticsSites) credentialExpired(principal entity.Principal) bool {
	return !principal.CredentialExpiresAt.IsZero() && !s.now().Before(principal.CredentialExpiresAt)
}

func (s *LogisticsSites) authorizeWrite(principal entity.Principal) error {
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
	if !record.Role.Has(entity.PermLogisticsSitesWrite) {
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
		return &apperr.Error{Kind: apperr.ErrNotFound, Code: "logistics_site.not_found", Detail: "Logistics site not found."}
	case errors.Is(err, database.ErrVersionMismatch):
		return apperr.ErrPreconditionFailed
	case errors.Is(err, database.ErrLogisticsSiteCodeTaken):
		return &apperr.Error{Kind: apperr.ErrConflict, Code: "logistics_site.code_taken", Detail: "A logistics site already uses this code."}
	case errors.Is(err, database.ErrLogisticsSiteNameTaken):
		return &apperr.Error{Kind: apperr.ErrConflict, Code: "logistics_site.name_taken", Detail: "An active logistics site already uses this name."}
	case errors.Is(err, database.ErrLogisticsSiteOwnerNotFound):
		return &apperr.Error{Kind: apperr.ErrValidation, Code: "logistics_site.owner_not_found", Detail: "The owner client was not found."}
	default:
		return err
	}
}
