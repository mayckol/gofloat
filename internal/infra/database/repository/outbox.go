package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
	"github.com/mayckol/gofloat/internal/infra/messaging"
)

// OutboxRepository queues status events in the transaction of their status change (Q8), and gives the
// worker what it publishes, recovers and cleans.
type OutboxRepository struct {
	pool *pgxpool.Pool
}

// NewOutboxRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewOutboxRepository(pool *pgxpool.Pool) *OutboxRepository {
	return &OutboxRepository{pool: pool}
}

func (r *OutboxRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// Insert queues e for the relay, with the trace context of ctx.
func (r *OutboxRepository) Insert(ctx context.Context, e entity.StatusEvent) error {
	payload, err := messaging.EncodeStatusEvent(e)
	if err != nil {
		return err
	}
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	traceContext, err := json.Marshal(carrier)
	if err != nil {
		return fmt.Errorf("trace context: %w", err)
	}
	return database.TranslateError(r.queries(ctx).InsertOutboxMessage(ctx, db.InsertOutboxMessageParams{
		EventID:      pgUUID(e.EventID),
		AggregateID:  pgUUID(e.CargoID),
		Type:         messaging.TopicStatusChanged,
		Payload:      payload,
		CreatedAt:    pgTime(e.OccurredAt),
		TraceContext: traceContext,
	}))
}

// Unpublished implements database.OutboxQueue.
func (r *OutboxRepository) Unpublished(ctx context.Context, limit int) ([]database.OutboxMessage, error) {
	rows, err := r.queries(ctx).ListUnpublishedOutbox(ctx, int32(limit))
	if err != nil {
		return nil, database.TranslateError(err)
	}
	messages := make([]database.OutboxMessage, 0, len(rows))
	for _, row := range rows {
		m, err := outboxMessage(row.ID, row.EventID, row.AggregateID, row.Type, row.Payload, row.TraceContext)
		if err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// MarkPublished implements database.OutboxQueue.
func (r *OutboxRepository) MarkPublished(ctx context.Context, ids []int64, at time.Time) error {
	return database.TranslateError(r.queries(ctx).MarkOutboxPublished(ctx, db.MarkOutboxPublishedParams{
		PublishedAt: pgTime(at), Ids: ids,
	}))
}

// Unaudited implements database.OutboxQueue.
func (r *OutboxRepository) Unaudited(ctx context.Context, afterID, throughID int64, limit int) ([]database.OutboxMessage, error) {
	rows, err := r.queries(ctx).ListUnauditedOutbox(ctx, db.ListUnauditedOutboxParams{
		AfterID: afterID, ThroughID: throughID, MaxRows: int32(limit),
	})
	if err != nil {
		return nil, database.TranslateError(err)
	}
	messages := make([]database.OutboxMessage, 0, len(rows))
	for _, row := range rows {
		m, err := outboxMessage(row.ID, row.EventID, row.AggregateID, row.Type, row.Payload, row.TraceContext)
		if err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// DeleteAudited implements database.OutboxQueue.
func (r *OutboxRepository) DeleteAudited(ctx context.Context, publishedBefore time.Time, limit int) (int64, error) {
	deleted, err := r.queries(ctx).DeleteAuditedOutbox(ctx, db.DeleteAuditedOutboxParams{
		PublishedBefore: pgTime(publishedBefore), MaxRows: int32(limit),
	})
	return deleted, database.TranslateError(err)
}

// Lag implements database.OutboxQueue.
func (r *OutboxRepository) Lag(ctx context.Context) (database.OutboxLag, error) {
	row, err := r.queries(ctx).OutboxLag(ctx)
	if err != nil {
		return database.OutboxLag{}, database.TranslateError(err)
	}
	return database.OutboxLag{
		Unpublished:       row.Unpublished,
		OldestUnpublished: optionalTime(row.OldestUnpublished),
	}, nil
}

// OldestUnaudited implements database.OutboxQueue.
func (r *OutboxRepository) OldestUnaudited(ctx context.Context) (*time.Time, error) {
	at, err := r.queries(ctx).OldestUnauditedOutbox(ctx)
	if err != nil {
		return nil, database.TranslateError(err)
	}
	return optionalTime(at), nil
}

func outboxMessage(id int64, eventID, cargoID pgtype.UUID, kind string, payload, traceContext []byte) (database.OutboxMessage, error) {
	m := database.OutboxMessage{
		ID: id, EventID: uuid.UUID(eventID.Bytes), CargoID: uuid.UUID(cargoID.Bytes), Type: kind, Payload: payload,
	}
	if err := json.Unmarshal(traceContext, &m.TraceContext); err != nil {
		return database.OutboxMessage{}, fmt.Errorf("outbox %d trace context: %w", id, err)
	}
	return m, nil
}
