package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// idempotencyTTL is how long a successful answer is replayed (Q16).
const idempotencyTTL = 24 * time.Hour

// claimLockTimeout bounds the wait for a key another request holds; the business locks after the claim
// keep the transaction's own timeout.
const claimLockTimeout = "2s"

// IdempotencyRepository keeps the answers of the two retry-safe POST routes (Q16).
type IdempotencyRepository struct {
	pool *pgxpool.Pool
}

// NewIdempotencyRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewIdempotencyRepository(pool *pgxpool.Pool) *IdempotencyRepository {
	return &IdempotencyRepository{pool: pool}
}

func (r *IdempotencyRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// Claim implements database.IdempotencyStore. It must run inside a transaction: the claim and the
// lock timeout both last until it ends.
func (r *IdempotencyRepository) Claim(ctx context.Context, client uuid.UUID, key entity.IdempotencyKey, now time.Time) (database.StoredKey, bool, error) {
	q := r.queries(ctx)
	previous, err := q.CurrentLockTimeout(ctx)
	if err != nil {
		return database.StoredKey{}, false, database.TranslateError(err)
	}
	if err := q.SetLocalLockTimeout(ctx, claimLockTimeout); err != nil {
		return database.StoredKey{}, false, database.TranslateError(err)
	}
	_, claimErr := q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{
		ClientID: pgUUID(client), Method: key.Method, Path: key.Path, Key: key.Key, RequestHash: key.RequestHash,
		CreatedAt: pgTime(now), ExpiresAt: pgTime(now.Add(idempotencyTTL)),
	})
	claimErr = database.TranslateError(claimErr)
	if claimErr != nil && !errors.Is(claimErr, database.ErrNotFound) {
		return database.StoredKey{}, false, claimErr // a failed statement ends the transaction: nothing to restore
	}
	if err := q.SetLocalLockTimeout(ctx, previous); err != nil {
		return database.StoredKey{}, false, database.TranslateError(err)
	}
	if claimErr == nil {
		return database.StoredKey{}, true, nil
	}
	row, err := q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{
		ClientID: pgUUID(client), Method: key.Method, Path: key.Path, Key: key.Key,
	})
	if err != nil {
		return database.StoredKey{}, false, database.TranslateError(err)
	}
	stored := database.StoredKey{
		RequestHash: row.RequestHash,
		Answer:      entity.Answer{Status: int(row.ResponseStatus.Int32), Body: row.ResponseBody},
	}
	if err := json.Unmarshal(row.ResponseHeaders, &stored.Answer.Headers); err != nil {
		return database.StoredKey{}, false, fmt.Errorf("stored idempotency headers: %w", err)
	}
	return stored, false, nil
}

// Store implements database.IdempotencyStore.
func (r *IdempotencyRepository) Store(ctx context.Context, client uuid.UUID, key entity.IdempotencyKey, answer entity.Answer) error {
	headers, err := json.Marshal(answer.Headers)
	if err != nil {
		return fmt.Errorf("idempotency headers: %w", err)
	}
	return database.TranslateError(r.queries(ctx).StoreIdempotentResponse(ctx, db.StoreIdempotentResponseParams{
		ResponseStatus:  pgtype.Int4{Int32: int32(answer.Status), Valid: true},
		ResponseHeaders: headers, ResponseBody: answer.Body,
		ClientID: pgUUID(client), Method: key.Method, Path: key.Path, Key: key.Key,
	}))
}

// DeleteExpired implements database.IdempotencyStore.
func (r *IdempotencyRepository) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	deleted, err := r.queries(ctx).DeleteExpiredIdempotencyKeys(ctx, pgTime(now))
	return deleted, database.TranslateError(err)
}
