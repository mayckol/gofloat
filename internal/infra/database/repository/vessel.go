package repository

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// VesselRepository stores vessels and their position log. Its errors come through database.TranslateError: a
// missing row is database.ErrNotFound, a taken name database.ErrUniqueViolation, a second correction of a position
// database.ErrUniqueViolation on vessel_positions_corrects_id_key.
type VesselRepository struct {
	pool *pgxpool.Pool
}

// NewVesselRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewVesselRepository(pool *pgxpool.Pool) *VesselRepository {
	return &VesselRepository{pool: pool}
}

func (r *VesselRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// Get returns the vessel with id, deleted or not.
func (r *VesselRepository) Get(ctx context.Context, id uuid.UUID) (entity.Vessel, error) {
	row, err := r.queries(ctx).GetVessel(ctx, pgUUID(id))
	if err != nil {
		return entity.Vessel{}, database.TranslateError(err)
	}
	return vesselFromRow(row.Vessel, row.FacilityOwnerClientID), nil
}

// Lock returns the vessel with id and holds its row until the transaction ends. Call it inside WithTx.
// The location it returns does not know its facility's owner; read the vessel again with Get to show it.
func (r *VesselRepository) Lock(ctx context.Context, id uuid.UUID) (entity.Vessel, error) {
	row, err := r.queries(ctx).LockVessel(ctx, pgUUID(id))
	if err != nil {
		return entity.Vessel{}, database.TranslateError(err)
	}
	return vesselFromRow(row, pgtype.UUID{}), nil
}

// ActiveLoad returns the exact all-owner load in thousandths of a tonne. The caller must pass
// the transaction context from WithTx and already hold the row lock on vesselID.
func (r *VesselRepository) ActiveLoad(ctx context.Context, vesselID uuid.UUID, excludeCargoID *uuid.UUID) (int64, error) {
	load, err := r.queries(ctx).ActiveVesselLoad(ctx, db.ActiveVesselLoadParams{
		VesselID:       pgUUID(vesselID),
		ExcludeCargoID: pgOptionalUUID(excludeCargoID),
	})
	return load, database.TranslateError(err)
}

// List returns the page q selects.
func (r *VesselRepository) List(ctx context.Context, q database.VesselQuery) ([]entity.Vessel, error) {
	params := db.ListVesselsParams{
		AfterCreatedAt: pgtype.Timestamptz{Time: q.AfterCreatedAt, Valid: true},
		AfterID:        pgUUID(q.AfterID),
		RowLimit:       int32(q.Limit), // at most 101: the request rules cap the limit at 100
	}
	if q.AfterCreatedAt.IsZero() {
		params.AfterCreatedAt = pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	}
	var rows []db.ListVesselsRow
	var err error
	if q.IncludeDeleted {
		rows, err = r.listWithDeleted(ctx, params)
	} else {
		rows, err = r.queries(ctx).ListVessels(ctx, params)
	}
	if err != nil {
		return nil, database.TranslateError(err)
	}
	vessels := make([]entity.Vessel, 0, len(rows))
	for _, row := range rows {
		vessels = append(vessels, vesselFromRow(row.Vessel, row.FacilityOwnerClientID))
	}
	return vessels, nil
}

// listWithDeleted runs ListVesselsWithDeleted, whose rows have the fields of ListVessels.
func (r *VesselRepository) listWithDeleted(ctx context.Context, params db.ListVesselsParams) ([]db.ListVesselsRow, error) {
	rows, err := r.queries(ctx).ListVesselsWithDeleted(ctx, db.ListVesselsWithDeletedParams(params))
	converted := make([]db.ListVesselsRow, len(rows))
	for i, row := range rows {
		converted[i] = db.ListVesselsRow(row)
	}
	return converted, err
}

// Insert stores v at version 1, updated when and by whom it was created.
func (r *VesselRepository) Insert(ctx context.Context, v entity.Vessel) error {
	latitude, longitude, facility := locationParams(v.Location)
	return database.TranslateError(r.queries(ctx).InsertVessel(ctx, db.InsertVesselParams{
		ID:             pgUUID(v.ID),
		Name:           v.Name,
		CapacityTonnes: v.CapacityTonnes,
		Latitude:       latitude,
		Longitude:      longitude,
		FacilityCode:   facility,
		CreatedAt:      pgTime(v.CreatedAt),
		CreatedBy:      pgUUID(v.CreatedBy),
	}))
}

// Update writes the changeable fields of v and moves its version on by one. The caller holds the row
// lock from Lock and has checked the version.
func (r *VesselRepository) Update(ctx context.Context, v entity.Vessel) error {
	latitude, longitude, facility := locationParams(v.Location)
	return database.TranslateError(r.queries(ctx).UpdateVessel(ctx, db.UpdateVesselParams{
		ID:             pgUUID(v.ID),
		Name:           v.Name,
		CapacityTonnes: v.CapacityTonnes,
		Latitude:       latitude,
		Longitude:      longitude,
		FacilityCode:   facility,
		DeletedAt:      pgOptionalTime(v.DeletedAt),
		DeletedBy:      pgNullableUUID(v.DeletedBy),
		UpdatedAt:      pgTime(v.UpdatedAt),
		UpdatedBy:      pgUUID(v.UpdatedBy),
	}))
}

// InsertPosition appends p to its vessel's log.
func (r *VesselRepository) InsertPosition(ctx context.Context, p entity.VesselPosition) error {
	_, _, facility := locationParams(&p.Location)
	return database.TranslateError(r.queries(ctx).InsertVesselPosition(ctx, db.InsertVesselPositionParams{
		ID:           pgUUID(p.ID),
		VesselID:     pgUUID(p.VesselID),
		Latitude:     *p.Location.Latitude,
		Longitude:    *p.Location.Longitude,
		FacilityCode: facility,
		RecordedAt:   pgTime(p.RecordedAt),
		CorrectsID:   pgOptionalUUID(p.CorrectsID),
		Note:         pgText(p.Note),
		CreatedBy:    pgUUID(p.CreatedBy),
	}))
}

// Position returns the position id of the vessel vesselID.
func (r *VesselRepository) Position(ctx context.Context, vesselID, id uuid.UUID) (entity.VesselPosition, error) {
	row, err := r.queries(ctx).GetVesselPosition(ctx, db.GetVesselPositionParams{ID: pgUUID(id), VesselID: pgUUID(vesselID)})
	if err != nil {
		return entity.VesselPosition{}, database.TranslateError(err)
	}
	return positionFromRow(row), nil
}

// LatestPosition returns the last position the vessel vesselID was given.
func (r *VesselRepository) LatestPosition(ctx context.Context, vesselID uuid.UUID) (entity.VesselPosition, error) {
	row, err := r.queries(ctx).GetLatestVesselPosition(ctx, pgUUID(vesselID))
	if err != nil {
		return entity.VesselPosition{}, database.TranslateError(err)
	}
	return positionFromRow(row), nil
}

func locationParams(l *entity.Location) (latitude, longitude *float64, facility pgtype.Text) {
	if l == nil {
		return nil, nil, pgtype.Text{}
	}
	return l.Latitude, l.Longitude, pgText(l.FacilityCode)
}

func vesselFromRow(row db.Vessel, facilityOwner pgtype.UUID) entity.Vessel {
	v := entity.Vessel{
		ID:             uuid.UUID(row.ID.Bytes),
		Name:           row.Name,
		CapacityTonnes: row.CapacityTonnes,
		Version:        row.Version,
		CreatedAt:      row.CreatedAt.Time.UTC(),
		CreatedBy:      uuid.UUID(row.CreatedBy.Bytes),
		UpdatedAt:      row.UpdatedAt.Time.UTC(),
		UpdatedBy:      uuid.UUID(row.UpdatedBy.Bytes),
		DeletedAt:      optionalTime(row.DeletedAt),
		DeletedBy:      uuid.UUID(row.DeletedBy.Bytes),
	}
	if row.Latitude != nil && row.Longitude != nil {
		l := entity.NewLocation(*row.Latitude, *row.Longitude, optionalText(row.FacilityCode), optionalUUID(facilityOwner))
		v.Location = &l
	}
	return v
}

func positionFromRow(row db.VesselPosition) entity.VesselPosition {
	return entity.VesselPosition{
		ID:         uuid.UUID(row.ID.Bytes),
		VesselID:   uuid.UUID(row.VesselID.Bytes),
		Location:   entity.NewLocation(row.Latitude, row.Longitude, optionalText(row.FacilityCode), nil),
		RecordedAt: row.RecordedAt.Time.UTC(),
		CorrectsID: optionalUUID(row.CorrectsID),
		Note:       optionalText(row.Note),
		CreatedBy:  uuid.UUID(row.CreatedBy.Bytes),
	}
}

func pgUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

func pgTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func optionalTime(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	utc := t.Time.UTC()
	return &utc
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
