package repository

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// TrackingRepository stores cargo histories. A second correction of an entry is database.ErrUniqueViolation
// on tracking_entries_corrects_id_key.
type TrackingRepository struct {
	pool *pgxpool.Pool
}

// NewTrackingRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewTrackingRepository(pool *pgxpool.Pool) *TrackingRepository {
	return &TrackingRepository{pool: pool}
}

func (r *TrackingRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// Insert adds e to its cargo's history.
func (r *TrackingRepository) Insert(ctx context.Context, e entity.TrackingEntry) error {
	latitude, longitude, facility := locationParams(e.Location)
	return database.TranslateError(r.queries(ctx).InsertTrackingEntry(ctx, db.InsertTrackingEntryParams{
		ID:           pgUUID(e.ID),
		CargoID:      pgUUID(e.CargoID),
		VesselID:     pgUUID(e.VesselID),
		Latitude:     latitude,
		Longitude:    longitude,
		FacilityCode: facility,
		StatusAtTime: db.CargoStatus(e.StatusAtTime),
		Source:       db.TrackingSource(e.Source),
		Visibility:   db.TrackingVisibility(e.Visibility),
		Note:         pgText(e.Note),
		RecordedAt:   pgTime(e.RecordedAt),
		CorrectsID:   pgOptionalUUID(e.CorrectsID),
		CreatedBy:    pgUUID(e.CreatedBy),
	}))
}

// Get returns the entry id of cargo cargoID.
func (r *TrackingRepository) Get(ctx context.Context, cargoID, id uuid.UUID) (entity.TrackingEntry, error) {
	row, err := r.queries(ctx).GetTrackingEntry(ctx, db.GetTrackingEntryParams{ID: pgUUID(id), CargoID: pgUUID(cargoID)})
	if err != nil {
		return entity.TrackingEntry{}, database.TranslateError(err)
	}
	return entryFromRow(row, pgtype.UUID{}), nil
}

// History returns up to q.Limit rows of the cargo's history after the cursor, oldest first: its entries
// and its vessel's positions while it was in transit. Each half reads its own index with its own limit,
// and the two are merged here (NFR-13).
func (r *TrackingRepository) History(ctx context.Context, q database.HistoryQuery) ([]entity.HistoryItem, error) {
	queries := r.queries(ctx)
	entries, err := queries.ListTrackingEntries(ctx, db.ListTrackingEntriesParams{
		CargoID: pgUUID(q.CargoID), AfterRecordedAt: pgTime(q.AfterRecordedAt), AfterID: pgUUID(q.AfterID),
		CustomerOnly: q.CustomerOnly, RowLimit: int32(q.Limit),
	})
	if err != nil {
		return nil, database.TranslateError(err)
	}
	items := make([]entity.HistoryItem, 0, len(entries))
	for _, row := range entries {
		items = append(items, entity.HistoryItem{
			TrackingEntry: entryFromRow(row.TrackingEntry, row.FacilityOwnerClientID),
			CorrectedBy:   optionalUUID(row.CorrectedBy),
		})
	}
	positions, err := r.transitPositions(ctx, queries, q)
	if err != nil {
		return nil, err
	}
	items = append(items, positions...)
	slices.SortFunc(items, func(a, b entity.HistoryItem) int {
		if c := a.RecordedAt.Compare(b.RecordedAt); c != 0 {
			return c
		}
		return bytes.Compare(a.ID[:], b.ID[:])
	})
	return items[:min(len(items), q.Limit)], nil
}

// transitPositions reads the vessel positions of the history page. A cargo that never left has none.
func (r *TrackingRepository) transitPositions(ctx context.Context, queries *db.Queries, q database.HistoryQuery) ([]entity.HistoryItem, error) {
	window, err := queries.GetTransitWindow(ctx, pgUUID(q.CargoID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, database.TranslateError(err)
	}
	rows, err := queries.ListTransitPositions(ctx, db.ListTransitPositionsParams{
		VesselID: window.VesselID, StartedAt: window.StartedAt, EndedAt: window.EndedAt,
		AfterRecordedAt: pgTime(q.AfterRecordedAt), AfterID: pgUUID(q.AfterID),
		CustomerOnly: q.CustomerOnly, RowLimit: int32(q.Limit),
	})
	if err != nil {
		return nil, database.TranslateError(err)
	}
	departure := storedLocation(window.Latitude, window.Longitude, window.FacilityCode, window.FacilityOwnerClientID)
	items := make([]entity.HistoryItem, 0, len(rows))
	for _, row := range rows {
		p := row.VesselPosition
		item := entity.HistoryItem{
			TrackingEntry: entity.TrackingEntry{
				ID: uuid.UUID(p.ID.Bytes), CargoID: q.CargoID, VesselID: uuid.UUID(p.VesselID.Bytes),
				Location:   storedLocation(&p.Latitude, &p.Longitude, p.FacilityCode, row.FacilityOwnerClientID),
				Source:     entity.SourceVesselPosition,
				Note:       optionalText(p.Note),
				RecordedAt: p.RecordedAt.Time.UTC(),
				CorrectsID: optionalUUID(p.CorrectsID),
				CreatedBy:  uuid.UUID(p.CreatedBy.Bytes),
			},
			CorrectedBy: optionalUUID(row.CorrectedBy),
			Previous:    departure,
		}
		if row.HasPrevious {
			// Only the facility is compared, so the query reads no coordinates for the previous position.
			item.Previous = new(entity.NewLocation(0, 0, optionalText(row.PreviousFacilityCode),
				optionalUUID(row.PreviousFacilityOwnerClientID)))
		}
		items = append(items, item)
	}
	return items, nil
}

func entryFromRow(row db.TrackingEntry, facilityOwner pgtype.UUID) entity.TrackingEntry {
	return entity.TrackingEntry{
		ID:           uuid.UUID(row.ID.Bytes),
		CargoID:      uuid.UUID(row.CargoID.Bytes),
		VesselID:     uuid.UUID(row.VesselID.Bytes),
		Location:     storedLocation(row.Latitude, row.Longitude, row.FacilityCode, facilityOwner),
		StatusAtTime: entity.CargoStatus(row.StatusAtTime),
		Source:       entity.TrackingSource(row.Source),
		Visibility:   entity.TrackingVisibility(row.Visibility),
		Note:         optionalText(row.Note),
		RecordedAt:   row.RecordedAt.Time.UTC(),
		CorrectsID:   optionalUUID(row.CorrectsID),
		CreatedBy:    uuid.UUID(row.CreatedBy.Bytes),
	}
}

// storedLocation is the location of a row, nil when it has no coordinates.
func storedLocation(latitude, longitude *float64, facility pgtype.Text, facilityOwner pgtype.UUID) *entity.Location {
	if latitude == nil || longitude == nil {
		return nil
	}
	return new(entity.NewLocation(*latitude, *longitude, optionalText(facility), optionalUUID(facilityOwner)))
}
