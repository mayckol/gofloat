package repository

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// AuditRepository writes cargo_events, the permanent audit of status events.
type AuditRepository struct {
	pool *pgxpool.Pool
}

// NewAuditRepository returns the repository on pool.
func NewAuditRepository(pool *pgxpool.Pool) *AuditRepository {
	return &AuditRepository{pool: pool}
}

// Insert implements database.AuditStore.
func (r *AuditRepository) Insert(ctx context.Context, e entity.StatusEvent, receivedAt time.Time) (bool, error) {
	inserted, err := db.New(database.QuerierFrom(ctx, r.pool)).InsertCargoEvent(ctx, db.InsertCargoEventParams{
		EventID: pgUUID(e.EventID), CargoID: pgUUID(e.CargoID),
		OldStatus: db.CargoStatus(e.OldStatus), NewStatus: db.CargoStatus(e.NewStatus),
		OccurredAt: pgTime(e.OccurredAt), ReceivedAt: pgTime(receivedAt),
	})
	return inserted == 1, database.TranslateError(err)
}
