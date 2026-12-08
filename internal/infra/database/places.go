package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

var (
	ErrPlaceCodeTaken     = errors.New("database: place code taken")
	ErrPlaceNameTaken     = errors.New("database: active place name taken")
	ErrPlaceOwnerNotFound = errors.New("database: place owner not found")
)

type PlacesRepository struct {
	pool *pgxpool.Pool
}

func NewPlacesRepository(pool *pgxpool.Pool) *PlacesRepository {
	return &PlacesRepository{pool: pool}
}

func (r *PlacesRepository) queries(ctx context.Context) *db.Queries {
	return db.New(QuerierFrom(ctx, r.pool))
}

func (r *PlacesRepository) GetVisible(ctx context.Context, principal entity.Principal, code string, includeInactive bool) (entity.Place, error) {
	row, err := r.queries(ctx).GetVisiblePlace(ctx, db.GetVisiblePlaceParams{
		Code: code, ClientID: pgUUID(principal.ID), InternalRead: principal.Role.Has(entity.PermInternalRead),
		IncludeInactive: includeInactive,
	})
	return placeResult(row, err)
}

// LockVisible keeps the visible row stable until the caller's transaction ends.
func (r *PlacesRepository) LockVisible(ctx context.Context, principal entity.Principal, code string) (entity.Place, error) {
	tx, ok := QuerierFrom(ctx, r.pool).(pgx.Tx)
	if !ok {
		return entity.Place{}, errors.New("database: locking a visible place requires a transaction")
	}
	row, err := db.New(tx).LockVisiblePlace(ctx, db.LockVisiblePlaceParams{
		Code: code, ClientID: pgUUID(principal.ID), InternalRead: principal.Role.Has(entity.PermInternalRead),
	})
	return placeResult(row, err)
}

func (r *PlacesRepository) ListVisible(ctx context.Context, principal entity.Principal, filter entity.PlaceFilter) ([]entity.Place, error) {
	q := r.queries(ctx)
	kind := db.NullPlaceKind{PlaceKind: db.PlaceKind(filter.Kind), Valid: filter.Kind != ""}
	var rows []db.Place
	var err error
	if principal.Role.Has(entity.PermInternalRead) {
		rows, err = q.ListAllPlaces(ctx, db.ListAllPlacesParams{
			AfterCode: filter.AfterCode, Kind: kind, IncludeInactive: filter.IncludeInactive, PageSize: filter.Limit,
		})
	} else {
		rows, err = q.ListClientPlaces(ctx, db.ListClientPlacesParams{
			AfterCode: filter.AfterCode, Kind: kind, IncludeInactive: filter.IncludeInactive, PageSize: filter.Limit,
			ClientID: pgUUID(principal.ID),
		})
	}
	if err != nil {
		return nil, TranslateError(err)
	}
	places := make([]entity.Place, 0, len(rows))
	for _, row := range rows {
		places = append(places, placeFromRow(row))
	}
	return places, nil
}

// Insert runs in the caller's transaction. An insert skipped by either unique constraint
// checks the immutable code in a fresh statement, so a duplicate code takes precedence.
func (r *PlacesRepository) Insert(ctx context.Context, in entity.NewPlace, actor uuid.UUID) (entity.Place, error) {
	q := r.queries(ctx)
	params := db.InsertPlaceParams{
		Code: in.Code, Name: in.Name, Kind: db.PlaceKind(in.Kind),
		Latitude: in.Latitude, Longitude: in.Longitude, ActorID: pgUUID(actor),
	}
	if in.Unlocode != nil {
		params.Unlocode = pgtype.Text{String: *in.Unlocode, Valid: true}
	}
	if in.OwnerClientID != nil {
		params.OwnerClientID = pgUUID(*in.OwnerClientID)
	}
	row, err := q.InsertPlace(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		exists, err := q.PlaceCodeExists(ctx, in.Code)
		if err != nil {
			return entity.Place{}, TranslateError(err)
		}
		if exists {
			return entity.Place{}, ErrPlaceCodeTaken
		}
		return entity.Place{}, ErrPlaceNameTaken
	}
	return placeResult(row, err)
}

// Lock acquires the row lock in the caller's write transaction.
func (r *PlacesRepository) Lock(ctx context.Context, code string) (entity.Place, error) {
	row, err := r.queries(ctx).LockPlace(ctx, code)
	return placeResult(row, err)
}

func (r *PlacesRepository) Update(ctx context.Context, place entity.Place, actor uuid.UUID) (entity.Place, error) {
	row, err := r.queries(ctx).UpdatePlace(ctx, db.UpdatePlaceParams{
		Code: place.Code, ExpectedVersion: place.Version, ActorID: pgUUID(actor),
		Name: place.Name, Kind: db.PlaceKind(place.Kind), Latitude: place.Latitude, Longitude: place.Longitude,
	})
	return placeWriteResult(row, err)
}

func (r *PlacesRepository) SetActive(ctx context.Context, code string, version int32, active bool, actor uuid.UUID) (entity.Place, error) {
	row, err := r.queries(ctx).SetPlaceActive(ctx, db.SetPlaceActiveParams{
		Code: code, ExpectedVersion: version, Active: active, ActorID: pgUUID(actor),
	})
	return placeWriteResult(row, err)
}

func placeWriteResult(row db.Place, err error) (entity.Place, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return entity.Place{}, ErrVersionMismatch
	}
	return placeResult(row, err)
}

func placeResult(row db.Place, err error) (entity.Place, error) {
	if err != nil {
		return entity.Place{}, translatePlaceError(err)
	}
	return placeFromRow(row), nil
}

var placeConstraintErrors = map[string]error{
	"places_active_name_key":      ErrPlaceNameTaken,
	"places_owner_client_id_fkey": ErrPlaceOwnerNotFound,
}

func translatePlaceError(err error) error {
	err = TranslateError(err)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if kind := placeConstraintErrors[pgErr.ConstraintName]; kind != nil {
			return fmt.Errorf("%w: %w", kind, err)
		}
	}
	return err
}

func placeFromRow(row db.Place) entity.Place {
	var unlocode *string
	if row.Unlocode.Valid {
		unlocode = &row.Unlocode.String
	}
	return entity.Place{
		Code: row.Code, Unlocode: unlocode, Name: row.Name, Kind: entity.PlaceKind(row.Kind),
		Latitude: row.Latitude, Longitude: row.Longitude, Version: row.Version,
		OwnerClientID: optionalPlaceUUID(row.OwnerClientID),
		CreatedAt:     row.CreatedAt.Time.UTC(), UpdatedAt: row.UpdatedAt.Time.UTC(),
		CreatedBy: uuid.UUID(row.CreatedBy.Bytes), UpdatedBy: uuid.UUID(row.UpdatedBy.Bytes),
		DeactivatedAt: optionalTime(row.DeactivatedAt), DeactivatedBy: optionalPlaceUUID(row.DeactivatedBy),
	}
}

func optionalPlaceUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	value := uuid.UUID(id.Bytes)
	return &value
}
