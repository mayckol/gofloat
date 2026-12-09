package repository

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
	"github.com/mayckol/gofloat/internal/infra/messaging"
)

// OutboxRepository queues status events in the transaction of their status change (Q8).
type OutboxRepository struct {
	pool *pgxpool.Pool
}

// NewOutboxRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewOutboxRepository(pool *pgxpool.Pool) *OutboxRepository {
	return &OutboxRepository{pool: pool}
}

// Insert queues e for the relay.
func (r *OutboxRepository) Insert(ctx context.Context, e entity.StatusEvent) error {
	payload, err := messaging.EncodeStatusEvent(e)
	if err != nil {
		return err
	}
	return database.TranslateError(db.New(database.QuerierFrom(ctx, r.pool)).InsertOutboxMessage(ctx, db.InsertOutboxMessageParams{
		EventID:     pgUUID(e.EventID),
		AggregateID: pgUUID(e.CargoID),
		Type:        messaging.TopicStatusChanged,
		Payload:     payload,
		CreatedAt:   pgTime(e.OccurredAt),
	}))
}
