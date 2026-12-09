package repository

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
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

var (
	ErrLogisticsSiteCodeTaken     = errors.New("database: site code taken")
	ErrLogisticsSiteNameTaken     = errors.New("database: active site name taken")
	ErrLogisticsSiteOwnerNotFound = errors.New("database: site owner not found")
)

var logisticsSiteConstraintErrors = map[string]error{
	"logistics_sites_active_name_key":      ErrLogisticsSiteNameTaken,
	"logistics_sites_owner_client_id_fkey": ErrLogisticsSiteOwnerNotFound,
}

type PostgresLogisticsSites struct {
	pool *pgxpool.Pool
}

func NewLogisticsSitesRepository(pool *pgxpool.Pool) *PostgresLogisticsSites {
	return &PostgresLogisticsSites{pool: pool}
}

func (r *PostgresLogisticsSites) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

func (r *PostgresLogisticsSites) GetVisible(ctx context.Context, principal entity.Principal, code string, includeInactive bool) (entity.LogisticsSite, error) {
	row, err := r.queries(ctx).GetVisibleLogisticsSite(ctx, db.GetVisibleLogisticsSiteParams{
		Code: code, ClientID: pgtype.UUID{Bytes: principal.ID, Valid: true}, InternalRead: principal.Role.Has(entity.PermInternalRead),
		IncludeInactive: includeInactive,
	})
	return logisticsSiteResult(row, err)
}

// LockVisible keeps the visible row stable until the caller's transaction ends.
func (r *PostgresLogisticsSites) LockVisible(ctx context.Context, principal entity.Principal, code string) (entity.LogisticsSite, error) {
	tx, ok := database.QuerierFrom(ctx, r.pool).(pgx.Tx)
	if !ok {
		return entity.LogisticsSite{}, errors.New("database: locking a visible site requires a transaction")
	}
	row, err := db.New(tx).LockVisibleLogisticsSite(ctx, db.LockVisibleLogisticsSiteParams{
		Code: code, ClientID: pgtype.UUID{Bytes: principal.ID, Valid: true}, InternalRead: principal.Role.Has(entity.PermInternalRead),
	})
	return logisticsSiteResult(row, err)
}

func (r *PostgresLogisticsSites) ListVisible(ctx context.Context, principal entity.Principal, filter entity.LogisticsSiteFilter) ([]entity.LogisticsSite, error) {
	q := r.queries(ctx)
	kind := db.NullLogisticsSiteKind{LogisticsSiteKind: db.LogisticsSiteKind(filter.Kind), Valid: filter.Kind != ""}
	var rows []db.LogisticsSite
	var err error
	if principal.Role.Has(entity.PermInternalRead) {
		rows, err = q.ListAllLogisticsSites(ctx, db.ListAllLogisticsSitesParams{
			AfterCode: filter.AfterCode, Kind: kind, IncludeInactive: filter.IncludeInactive, PageSize: filter.Limit,
		})
	} else {
		rows, err = q.ListClientLogisticsSites(ctx, db.ListClientLogisticsSitesParams{
			AfterCode: filter.AfterCode, Kind: kind, IncludeInactive: filter.IncludeInactive, PageSize: filter.Limit,
			ClientID: pgtype.UUID{Bytes: principal.ID, Valid: true},
		})
	}
	if err != nil {
		return nil, database.TranslateError(err)
	}
	sites := make([]entity.LogisticsSite, 0, len(rows))
	for _, row := range rows {
		sites = append(sites, logisticsSiteFromRow(row))
	}
	return sites, nil
}

// Insert requires a READ COMMITTED transaction. After a skipped insert, the conflict
// probe needs a fresh snapshot to see a concurrently committed code.
func (r *PostgresLogisticsSites) Insert(ctx context.Context, in entity.NewLogisticsSite, actor uuid.UUID) (entity.LogisticsSite, error) {
	tx, ok := database.QuerierFrom(ctx, r.pool).(pgx.Tx)
	if !ok {
		return entity.LogisticsSite{}, errors.New("database: inserting a site requires a transaction")
	}
	q := db.New(tx)
	params := db.InsertLogisticsSiteParams{
		Code: in.Code, Name: in.Name, Kind: db.LogisticsSiteKind(in.Kind),
		Latitude: in.Latitude, Longitude: in.Longitude, ActorID: pgtype.UUID{Bytes: actor, Valid: true},
	}
	if in.Unlocode != nil {
		params.Unlocode = pgtype.Text{String: *in.Unlocode, Valid: true}
	}
	if in.OwnerClientID != nil {
		params.OwnerClientID = pgtype.UUID{Bytes: *in.OwnerClientID, Valid: true}
	}
	row, err := q.InsertLogisticsSite(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		exists, err := q.LogisticsSiteCodeExists(ctx, in.Code)
		if err != nil {
			return entity.LogisticsSite{}, database.TranslateError(err)
		}
		if exists {
			return entity.LogisticsSite{}, ErrLogisticsSiteCodeTaken
		}
		return entity.LogisticsSite{}, ErrLogisticsSiteNameTaken
	}
	return logisticsSiteResult(row, err)
}

// Lock acquires the row lock in the caller's write transaction.
func (r *PostgresLogisticsSites) Lock(ctx context.Context, code string) (entity.LogisticsSite, error) {
	tx, ok := database.QuerierFrom(ctx, r.pool).(pgx.Tx)
	if !ok {
		return entity.LogisticsSite{}, errors.New("database: locking a site requires a transaction")
	}
	row, err := db.New(tx).LockLogisticsSite(ctx, code)
	return logisticsSiteResult(row, err)
}

func (r *PostgresLogisticsSites) Update(ctx context.Context, site entity.LogisticsSite, actor uuid.UUID) (entity.LogisticsSite, error) {
	row, err := r.queries(ctx).UpdateLogisticsSite(ctx, db.UpdateLogisticsSiteParams{
		Code: site.Code, ExpectedVersion: site.Version, ActorID: pgtype.UUID{Bytes: actor, Valid: true},
		Name: site.Name, Kind: db.LogisticsSiteKind(site.Kind), Latitude: site.Latitude, Longitude: site.Longitude,
	})
	return logisticsSiteWriteResult(row, err)
}

func (r *PostgresLogisticsSites) SetActive(ctx context.Context, code string, version int32, active bool, actor uuid.UUID) (entity.LogisticsSite, error) {
	row, err := r.queries(ctx).SetLogisticsSiteActive(ctx, db.SetLogisticsSiteActiveParams{
		Code: code, ExpectedVersion: version, Active: active, ActorID: pgtype.UUID{Bytes: actor, Valid: true},
	})
	return logisticsSiteWriteResult(row, err)
}

func logisticsSiteWriteResult(row db.LogisticsSite, err error) (entity.LogisticsSite, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return entity.LogisticsSite{}, database.ErrVersionMismatch
	}
	return logisticsSiteResult(row, err)
}

func logisticsSiteResult(row db.LogisticsSite, err error) (entity.LogisticsSite, error) {
	if err != nil {
		return entity.LogisticsSite{}, translateLogisticsSiteError(err)
	}
	return logisticsSiteFromRow(row), nil
}

func translateLogisticsSiteError(err error) error {
	err = database.TranslateError(err)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		if kind := logisticsSiteConstraintErrors[pgErr.ConstraintName]; kind != nil {
			return fmt.Errorf("%w: %w", kind, err)
		}
	}
	return err
}

func logisticsSiteFromRow(row db.LogisticsSite) entity.LogisticsSite {
	var unlocode *string
	if row.Unlocode.Valid {
		unlocode = &row.Unlocode.String
	}
	site := entity.LogisticsSite{
		Code: row.Code, Unlocode: unlocode, Name: row.Name, Kind: entity.LogisticsSiteKind(row.Kind),
		Latitude: row.Latitude, Longitude: row.Longitude, Version: row.Version,
		OwnerClientID: optionalLogisticsSiteUUID(row.OwnerClientID),
		CreatedAt:     row.CreatedAt.Time.UTC(), UpdatedAt: row.UpdatedAt.Time.UTC(),
		CreatedBy: uuid.UUID(row.CreatedBy.Bytes), UpdatedBy: uuid.UUID(row.UpdatedBy.Bytes),
		DeactivatedBy: optionalLogisticsSiteUUID(row.DeactivatedBy),
	}
	if row.DeactivatedAt.Valid {
		at := row.DeactivatedAt.Time.UTC()
		site.DeactivatedAt = &at
	}
	return site
}

func optionalLogisticsSiteUUID(id pgtype.UUID) *uuid.UUID {
	if !id.Valid {
		return nil
	}
	value := uuid.UUID(id.Bytes)
	return &value
}
