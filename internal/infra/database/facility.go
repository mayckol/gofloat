package database

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// FacilityRepository stores facilities. Its errors come through TranslateError: a missing row is
// ErrNotFound, a taken code or active name ErrUniqueViolation, an unknown owner ErrFKViolation.
type FacilityRepository struct {
	pool *pgxpool.Pool
}

// NewFacilityRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewFacilityRepository(pool *pgxpool.Pool) *FacilityRepository {
	return &FacilityRepository{pool: pool}
}

func (r *FacilityRepository) queries(ctx context.Context) *db.Queries {
	return db.New(QuerierFrom(ctx, r.pool))
}

// Get returns the facility with code, active or not.
func (r *FacilityRepository) Get(ctx context.Context, code string) (entity.Facility, error) {
	row, err := r.queries(ctx).GetFacility(ctx, code)
	if err != nil {
		return entity.Facility{}, TranslateError(err)
	}
	return facilityFromRow(row), nil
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
		CreatedBy:     f.CreatedBy,
	})
	if err != nil {
		return entity.Facility{}, TranslateError(err)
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
		DeactivatedBy: row.DeactivatedBy.String,
		CreatedAt:     row.CreatedAt.Time.UTC(),
		CreatedBy:     row.CreatedBy,
		UpdatedAt:     row.UpdatedAt.Time.UTC(),
		UpdatedBy:     row.UpdatedBy,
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

func pgOptionalUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgUUID(*id)
}

func optionalUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	u := uuid.UUID(id.Bytes)
	return &u
}
