// Package repository holds the Postgres repositories: each maps sqlc rows to internal/entity types and
// returns errors through database.TranslateError. The store interfaces they implement, the query types,
// transactions and error sentinels stay in package database.
package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// APIAccessRepository stores API clients and their keys. Rows are never deleted. Its errors come
// through database.TranslateError, so a missing row is database.ErrNotFound and a duplicate client name
// database.ErrUniqueViolation.
type APIAccessRepository struct {
	pool *pgxpool.Pool
}

// NewAPIAccessRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewAPIAccessRepository(pool *pgxpool.Pool) *APIAccessRepository {
	return &APIAccessRepository{pool: pool}
}

func (r *APIAccessRepository) queries(ctx context.Context) *db.Queries {
	return db.New(database.QuerierFrom(ctx, r.pool))
}

// CreateClient stores an active client.
func (r *APIAccessRepository) CreateClient(ctx context.Context, id uuid.UUID, name, role string) (database.APIClient, error) {
	row, err := r.queries(ctx).CreateAPIClient(ctx, db.CreateAPIClientParams{
		ID:   pgUUID(id),
		Name: name,
		Role: db.ApiRole(role),
	})
	if err != nil {
		return database.APIClient{}, database.TranslateError(err)
	}
	return clientFromRow(row), nil
}

// ClientByName returns the client called name.
func (r *APIAccessRepository) ClientByName(ctx context.Context, name string) (database.APIClient, error) {
	row, err := r.queries(ctx).GetAPIClientByName(ctx, name)
	if err != nil {
		return database.APIClient{}, database.TranslateError(err)
	}
	return clientFromRow(row), nil
}

// DisableClient disables the client called name on behalf of by. A client already disabled keeps
// its first disabled_at and disabled_by: it comes back unchanged, with disabledNow false.
func (r *APIAccessRepository) DisableClient(ctx context.Context, name, by string) (client database.APIClient, disabledNow bool, err error) {
	row, err := r.queries(ctx).DisableAPIClient(ctx, db.DisableAPIClientParams{DisabledBy: by, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		client, err = r.ClientByName(ctx, name)
		return client, false, err
	}
	if err != nil {
		return database.APIClient{}, false, database.TranslateError(err)
	}
	return clientFromRow(row), true, nil
}

// CreateKey stores a new key of an active client. When the client is unknown or disabled, a
// disable still in progress included, it stores nothing and fails with database.ErrNotFound.
func (r *APIAccessRepository) CreateKey(ctx context.Context, key database.NewAPIKey) (database.APIKey, error) {
	row, err := r.queries(ctx).CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyID:      key.KeyID,
		Env:        key.Env,
		ClientID:   pgUUID(key.ClientID),
		SecretHash: key.SecretHash[:],
		CreatedAt:  pgTime(key.CreatedAt),
		ExpiresAt:  pgTime(key.ExpiresAt),
	})
	if err != nil {
		return database.APIKey{}, database.TranslateError(err)
	}
	return keyFromRow(row), nil
}

// KeyByID returns the key whose key_id is keyID.
func (r *APIAccessRepository) KeyByID(ctx context.Context, keyID string) (database.APIKey, error) {
	row, err := r.queries(ctx).GetAPIKey(ctx, keyID)
	if err != nil {
		return database.APIKey{}, database.TranslateError(err)
	}
	return keyFromRow(row), nil
}

// RevokeKey revokes the key keyID on behalf of by. A key already revoked keeps its first
// revoked_at and revoked_by: it comes back unchanged, with revokedNow false.
func (r *APIAccessRepository) RevokeKey(ctx context.Context, keyID, by string) (key database.APIKey, revokedNow bool, err error) {
	row, err := r.queries(ctx).RevokeAPIKey(ctx, db.RevokeAPIKeyParams{RevokedBy: by, KeyID: keyID})
	if errors.Is(err, pgx.ErrNoRows) {
		key, err = r.KeyByID(ctx, keyID)
		return key, false, err
	}
	if err != nil {
		return database.APIKey{}, false, database.TranslateError(err)
	}
	return keyFromRow(row), true, nil
}

// ListLiveKeys returns every key that is not revoked, not expired by the database clock and whose
// client is not disabled.
func (r *APIAccessRepository) ListLiveKeys(ctx context.Context) ([]database.LiveKey, error) {
	rows, err := r.queries(ctx).ListLiveAPIKeys(ctx)
	if err != nil {
		return nil, database.TranslateError(err)
	}
	keys := make([]database.LiveKey, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, database.LiveKey{
			KeyID:      row.KeyID,
			Env:        row.Env,
			ClientID:   uuid.UUID(row.ClientID.Bytes),
			ClientName: row.ClientName,
			Role:       string(row.Role),
			SecretHash: [32]byte(row.SecretHash),
			ExpiresAt:  row.ExpiresAt.Time.UTC(),
		})
	}
	return keys, nil
}

// MarkKeysUsed writes the last use of each key_id in lastUsed in one UPDATE. It never moves
// last_used_at back, never changes updated_at, and skips key_ids that are not stored.
func (r *APIAccessRepository) MarkKeysUsed(ctx context.Context, lastUsed map[string]time.Time) error {
	params := db.MarkAPIKeysUsedParams{
		KeyIds:  make([]string, 0, len(lastUsed)),
		UsedAts: make([]pgtype.Timestamptz, 0, len(lastUsed)),
	}
	for keyID, usedAt := range lastUsed {
		params.KeyIds = append(params.KeyIds, keyID)
		params.UsedAts = append(params.UsedAts, pgTime(usedAt))
	}
	return database.TranslateError(r.queries(ctx).MarkAPIKeysUsed(ctx, params))
}

func clientFromRow(row db.ApiClient) database.APIClient {
	return database.APIClient{
		ID:         uuid.UUID(row.ID.Bytes),
		Name:       row.Name,
		Role:       string(row.Role),
		DisabledAt: optionalTime(row.DisabledAt),
		DisabledBy: row.DisabledBy.String,
		CreatedAt:  row.CreatedAt.Time.UTC(),
		UpdatedAt:  row.UpdatedAt.Time.UTC(),
	}
}

func keyFromRow(row db.ApiKey) database.APIKey {
	return database.APIKey{
		KeyID:      row.KeyID,
		Env:        row.Env,
		ClientID:   uuid.UUID(row.ClientID.Bytes),
		SecretHash: [32]byte(row.SecretHash),
		CreatedAt:  row.CreatedAt.Time.UTC(),
		ExpiresAt:  row.ExpiresAt.Time.UTC(),
		RevokedAt:  optionalTime(row.RevokedAt),
		RevokedBy:  row.RevokedBy.String,
		UpdatedAt:  row.UpdatedAt.Time.UTC(),
		LastUsedAt: optionalTime(row.LastUsedAt),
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
