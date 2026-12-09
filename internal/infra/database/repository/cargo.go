package repository

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// CargoRepository stores caller-scoped cargo bookings.
type CargoRepository struct {
	pool *pgxpool.Pool
}

// NewCargoRepository returns the repository on pool. Inside WithTx it joins the transaction.
func NewCargoRepository(pool *pgxpool.Pool) *CargoRepository {
	return &CargoRepository{pool: pool}
}

func (r *CargoRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// Get returns cargo visible to p, or database.ErrNotFound.
func (r *CargoRepository) Get(ctx context.Context, p entity.Principal, id uuid.UUID) (entity.Cargo, error) {
	row, err := r.queries(ctx).GetCargo(ctx, db.GetCargoParams{ID: pgUUID(id), ScopeOwnerID: cargoScopeOwner(p)})
	if err != nil {
		return entity.Cargo{}, database.TranslateError(err)
	}
	return cargoFromRow(row.Cargo, row.OwnerRole), nil
}

// Lock returns cargo visible to p and holds its row lock until the transaction ends.
func (r *CargoRepository) Lock(ctx context.Context, p entity.Principal, id uuid.UUID) (entity.Cargo, error) {
	row, err := r.queries(ctx).LockCargo(ctx, db.LockCargoParams{ID: pgUUID(id), ScopeOwnerID: cargoScopeOwner(p)})
	if err != nil {
		return entity.Cargo{}, database.TranslateError(err)
	}
	return cargoFromRow(row.Cargo, row.OwnerRole), nil
}

// List returns the visible page q selects.
func (r *CargoRepository) List(ctx context.Context, p entity.Principal, q database.CargoQuery) ([]entity.Cargo, error) {
	rows, err := r.queries(ctx).ListCargoes(ctx, db.ListCargoesParams{
		ScopeOwnerID:   cargoScopeOwner(p),
		Status:         db.NullCargoStatus{CargoStatus: db.CargoStatus(q.Status), Valid: q.Status != ""},
		VesselID:       pgOptionalUUID(q.VesselID),
		AfterCreatedAt: pgtype.Timestamptz{Time: q.AfterCreatedAt, Valid: !q.AfterCreatedAt.IsZero()},
		AfterID:        pgUUID(q.AfterID),
		RowLimit:       int32(q.Limit), // at most 101: the request rules cap the limit at 100
	})
	if err != nil {
		return nil, database.TranslateError(err)
	}
	cargoes := make([]entity.Cargo, 0, len(rows))
	for _, row := range rows {
		cargoes = append(cargoes, cargoFromRow(row.Cargo, row.OwnerRole))
	}
	return cargoes, nil
}

// Insert stores a pending booking at version 1, owned and created by p. The caller holds the vessel lock.
func (r *CargoRepository) Insert(ctx context.Context, p entity.Principal, c entity.Cargo) (entity.Cargo, error) {
	originLat, originLon, originCode := locationParams(&c.Origin)
	destLat, destLon, destCode := locationParams(&c.Destination)
	row, err := r.queries(ctx).InsertCargo(ctx, db.InsertCargoParams{
		ID:                      pgUUID(c.ID),
		Description:             c.Description,
		WeightTonnes:            c.WeightTonnes,
		VesselID:                pgUUID(c.VesselID),
		OriginLatitude:          originLat,
		OriginLongitude:         originLon,
		OriginFacilityCode:      originCode,
		DestinationLatitude:     destLat,
		DestinationLongitude:    destLon,
		DestinationFacilityCode: destCode,
		ActorClientID:           pgUUID(p.ID),
		CreatedAt:               pgTime(c.CreatedAt),
	})
	if err != nil {
		return entity.Cargo{}, database.TranslateError(err)
	}
	return cargoFromRow(row.Cargo, row.OwnerRole), nil
}

// Update writes a visible cargo at c.Version, returning it at the next version. The caller holds
// the cargo lock and the vessel locks needed for changes to active load.
func (r *CargoRepository) Update(ctx context.Context, p entity.Principal, c entity.Cargo) (entity.Cargo, error) {
	originLat, originLon, originCode := locationParams(&c.Origin)
	destLat, destLon, destCode := locationParams(&c.Destination)
	row, err := r.queries(ctx).UpdateCargo(ctx, db.UpdateCargoParams{
		ID:                      pgUUID(c.ID),
		ScopeOwnerID:            cargoScopeOwner(p),
		ExpectedVersion:         c.Version,
		Description:             c.Description,
		WeightTonnes:            c.WeightTonnes,
		Status:                  db.CargoStatus(c.Status),
		VesselID:                pgUUID(c.VesselID),
		OriginLatitude:          originLat,
		OriginLongitude:         originLon,
		OriginFacilityCode:      originCode,
		DestinationLatitude:     destLat,
		DestinationLongitude:    destLon,
		DestinationFacilityCode: destCode,
		UpdatedAt:               pgTime(c.UpdatedAt),
		ActorClientID:           pgUUID(p.ID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Check scope under lock before reporting a version conflict.
		if _, err := r.Lock(ctx, p, c.ID); err != nil {
			return entity.Cargo{}, err
		}
		return entity.Cargo{}, database.ErrVersionMismatch
	}
	if err != nil {
		return entity.Cargo{}, database.TranslateError(err)
	}
	return cargoFromRow(row.Cargo, row.OwnerRole), nil
}

func cargoScopeOwner(p entity.Principal) pgtype.UUID {
	if p.Role.Has(entity.PermCargoesAll) {
		return pgtype.UUID{}
	}
	return pgUUID(p.ID)
}

func cargoFromRow(row db.Cargo, ownerRole db.ApiRole) entity.Cargo {
	return entity.Cargo{
		ID:           uuid.UUID(row.ID.Bytes),
		Description:  row.Description,
		WeightTonnes: row.WeightTonnes,
		Status:       entity.CargoStatus(row.Status),
		VesselID:     uuid.UUID(row.VesselID.Bytes),
		Origin: entity.Location{
			Latitude:     row.OriginLatitude,
			Longitude:    row.OriginLongitude,
			FacilityCode: optionalText(row.OriginFacilityCode),
		},
		Destination: entity.Location{
			Latitude:     row.DestinationLatitude,
			Longitude:    row.DestinationLongitude,
			FacilityCode: optionalText(row.DestinationFacilityCode),
		},
		OwnerClientID: uuid.UUID(row.OwnerClientID.Bytes),
		OwnerRole:     entity.Role(ownerRole),
		Version:       row.Version,
		CreatedAt:     row.CreatedAt.Time.UTC(),
		CreatedBy:     uuid.UUID(row.CreatedBy.Bytes),
		UpdatedAt:     row.UpdatedAt.Time.UTC(),
		UpdatedBy:     uuid.UUID(row.UpdatedBy.Bytes),
	}
}
