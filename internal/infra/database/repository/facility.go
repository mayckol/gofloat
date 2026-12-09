package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// FacilityRepository stores facilities. Its errors come through database.TranslateError: a missing row is
// database.ErrNotFound, a taken code or active name database.ErrUniqueViolation, an unknown owner database.ErrFKViolation.
type FacilityRepository struct {
	pool *pgxpool.Pool
}

// NewFacilityRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewFacilityRepository(pool *pgxpool.Pool) *FacilityRepository {
	return &FacilityRepository{pool: pool}
}

func (r *FacilityRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// Get returns the facility with code, active or not.
func (r *FacilityRepository) Get(ctx context.Context, code string) (entity.Facility, error) {
	row, err := r.queries(ctx).GetFacility(ctx, code)
	if err != nil {
		return entity.Facility{}, database.TranslateError(err)
	}
	return facilityFromRow(row), nil
}

// LockForShare reads a facility and prevents changes to it until the calling transaction ends.
func (r *FacilityRepository) LockForShare(ctx context.Context, code string) (entity.Facility, error) {
	row, err := r.queries(ctx).LockFacilityForShare(ctx, code)
	if err != nil {
		return entity.Facility{}, database.TranslateError(err)
	}
	return facilityFromRow(row), nil
}

// List returns the page q selects.
func (r *FacilityRepository) List(ctx context.Context, q database.FacilityQuery) ([]entity.Facility, error) {
	rows, err := r.queries(ctx).ListFacilities(ctx, db.ListFacilitiesParams{
		AfterCode:       q.AfterCode,
		Kind:            db.NullFacilityKind{FacilityKind: db.FacilityKind(q.Kind), Valid: q.Kind != ""},
		IncludeInactive: q.IncludeInactive,
		ClientID:        pgOptionalUUID(q.VisibleTo),
		RowLimit:        int32(q.Limit), // at most 101: the request rules cap the limit at 100
	})
	if err != nil {
		return nil, database.TranslateError(err)
	}
	facilities := make([]entity.Facility, 0, len(rows))
	for _, row := range rows {
		facilities = append(facilities, facilityFromRow(row))
	}
	return facilities, nil
}

// Insert stores f at version 1, updated when and by whom it was created, and returns it as stored.
func (r *FacilityRepository) Insert(ctx context.Context, f entity.Facility) (entity.Facility, error) {
	row, err := r.queries(ctx).InsertFacility(ctx, db.InsertFacilityParams{
		Code:          f.Code,
		Unlocode:      pgText(f.UNLOCODE),
		Name:          f.Name,
		Kind:          db.FacilityKind(f.Kind),
		Latitude:      f.Latitude,
		Longitude:     f.Longitude,
		OwnerClientID: pgOptionalUUID(f.OwnerClientID),
		CreatedAt:     pgTime(f.CreatedAt),
		CreatedBy:     pgNullableUUID(f.CreatedBy),
	})
	if err != nil {
		return entity.Facility{}, database.TranslateError(err)
	}
	return facilityFromRow(row), nil
}

// Update writes the changeable fields of f if the stored facility is still at f.Version, and returns it
// at the next version. A facility that changed in between gives database.ErrVersionMismatch.
func (r *FacilityRepository) Update(ctx context.Context, f entity.Facility) (entity.Facility, error) {
	row, err := r.queries(ctx).UpdateFacility(ctx, db.UpdateFacilityParams{
		Name:            f.Name,
		Kind:            db.FacilityKind(f.Kind),
		Latitude:        f.Latitude,
		Longitude:       f.Longitude,
		DeactivatedAt:   pgOptionalTime(f.DeactivatedAt),
		DeactivatedBy:   pgNullableUUID(f.DeactivatedBy),
		UpdatedAt:       pgTime(f.UpdatedAt),
		UpdatedBy:       pgNullableUUID(f.UpdatedBy),
		Code:            f.Code,
		ExpectedVersion: f.Version,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return entity.Facility{}, database.ErrVersionMismatch
	}
	if err != nil {
		return entity.Facility{}, database.TranslateError(err)
	}
	return facilityFromRow(row), nil
}

func facilityFromRow(row db.Facility) entity.Facility {
	return entity.Facility{
		Code:          row.Code,
		UNLOCODE:      optionalText(row.Unlocode),
		Name:          row.Name,
		Kind:          entity.FacilityKind(row.Kind),
		Latitude:      row.Latitude,
		Longitude:     row.Longitude,
		OwnerClientID: optionalUUID(row.OwnerClientID),
		Version:       row.Version,
		DeactivatedAt: optionalTime(row.DeactivatedAt),
		DeactivatedBy: uuid.UUID(row.DeactivatedBy.Bytes),
		CreatedAt:     row.CreatedAt.Time.UTC(),
		CreatedBy:     uuid.UUID(row.CreatedBy.Bytes),
		UpdatedAt:     row.UpdatedAt.Time.UTC(),
		UpdatedBy:     uuid.UUID(row.UpdatedBy.Bytes),
	}
}

func pgText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

func optionalText(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}

func pgOptionalTime(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgTime(*t)
}

func pgOptionalUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgUUID(*id)
}

// pgNullableUUID stores uuid.Nil as null.
func pgNullableUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: id != uuid.Nil}
}

func optionalUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	u := uuid.UUID(id.Bytes)
	return &u
}
