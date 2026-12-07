package database

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// APIClient is a stored api_clients row. Role is the api_role value as text. DisabledBy is empty
// and DisabledAt nil while the client is active. Times are UTC.
type APIClient struct {
	ID         uuid.UUID
	Name       string
	Role       string
	DisabledAt *time.Time
	DisabledBy string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// APIKey is a stored api_keys row. RevokedBy is empty and RevokedAt nil until the key is revoked;
// LastUsedAt stays nil until a use is written. Times are UTC.
type APIKey struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	SecretHash [32]byte
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	RevokedBy  string
	UpdatedAt  time.Time
	LastUsedAt *time.Time
}

// NewAPIKey is what CreateKey stores. ExpiresAt must be after CreatedAt and at most 90 days later.
type NewAPIKey struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	SecretHash [32]byte
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// LiveKey is a key that may still authenticate: not revoked, not expired and of a client that is
// not disabled, with the name and role of that client.
type LiveKey struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	ClientName string
	Role       string
	SecretHash [32]byte
	ExpiresAt  time.Time
}

// APIAccessRepository stores API clients and their keys. Rows are never deleted. Its errors come
// through TranslateError, so a missing row is ErrNotFound and a duplicate client name
// ErrUniqueViolation.
type APIAccessRepository struct {
	pool *pgxpool.Pool
}

// NewAPIAccessRepository returns the repository on pool. Inside a WithTx it joins the transaction.
func NewAPIAccessRepository(pool *pgxpool.Pool) *APIAccessRepository {
	return &APIAccessRepository{pool: pool}
}

func (r *APIAccessRepository) queries(ctx context.Context) *db.Queries {
	return db.New(QuerierFrom(ctx, r.pool))
}

// CreateClient stores an active client.
func (r *APIAccessRepository) CreateClient(ctx context.Context, id uuid.UUID, name, role string) (APIClient, error) {
	row, err := r.queries(ctx).CreateAPIClient(ctx, db.CreateAPIClientParams{
		ID:   pgUUID(id),
		Name: name,
		Role: db.ApiRole(role),
	})
	if err != nil {
		return APIClient{}, TranslateError(err)
	}
	return clientFromRow(row), nil
}

// ClientByName returns the client called name.
func (r *APIAccessRepository) ClientByName(ctx context.Context, name string) (APIClient, error) {
	row, err := r.queries(ctx).GetAPIClientByName(ctx, name)
	if err != nil {
		return APIClient{}, TranslateError(err)
	}
	return clientFromRow(row), nil
}

// DisableClient disables the client called name on behalf of by. A client already disabled keeps
// its first disabled_at and disabled_by: it comes back unchanged, with disabledNow false.
func (r *APIAccessRepository) DisableClient(ctx context.Context, name, by string) (client APIClient, disabledNow bool, err error) {
	row, err := r.queries(ctx).DisableAPIClient(ctx, db.DisableAPIClientParams{DisabledBy: by, Name: name})
	if errors.Is(err, pgx.ErrNoRows) {
		client, err = r.ClientByName(ctx, name)
		return client, false, err
	}
	if err != nil {
		return APIClient{}, false, TranslateError(err)
	}
	return clientFromRow(row), true, nil
}

// CreateKey stores a new key of an active client. When the client is unknown or disabled, a
// disable still in progress included, it stores nothing and fails with ErrNotFound.
func (r *APIAccessRepository) CreateKey(ctx context.Context, key NewAPIKey) (APIKey, error) {
	row, err := r.queries(ctx).CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyID:      key.KeyID,
		Env:        key.Env,
		ClientID:   pgUUID(key.ClientID),
		SecretHash: key.SecretHash[:],
		CreatedAt:  pgTime(key.CreatedAt),
		ExpiresAt:  pgTime(key.ExpiresAt),
	})
	if err != nil {
		return APIKey{}, TranslateError(err)
	}
	return keyFromRow(row), nil
}

// KeyByID returns the key whose key_id is keyID.
func (r *APIAccessRepository) KeyByID(ctx context.Context, keyID string) (APIKey, error) {
	row, err := r.queries(ctx).GetAPIKey(ctx, keyID)
	if err != nil {
		return APIKey{}, TranslateError(err)
	}
	return keyFromRow(row), nil
}

// RevokeKey revokes the key keyID on behalf of by. A key already revoked keeps its first
// revoked_at and revoked_by: it comes back unchanged, with revokedNow false.
func (r *APIAccessRepository) RevokeKey(ctx context.Context, keyID, by string) (key APIKey, revokedNow bool, err error) {
	row, err := r.queries(ctx).RevokeAPIKey(ctx, db.RevokeAPIKeyParams{RevokedBy: by, KeyID: keyID})
	if errors.Is(err, pgx.ErrNoRows) {
		key, err = r.KeyByID(ctx, keyID)
		return key, false, err
	}
	if err != nil {
		return APIKey{}, false, TranslateError(err)
	}
	return keyFromRow(row), true, nil
}

// ListLiveKeys returns every key that is not revoked, not expired by the database clock and whose
// client is not disabled.
func (r *APIAccessRepository) ListLiveKeys(ctx context.Context) ([]LiveKey, error) {
	rows, err := r.queries(ctx).ListLiveAPIKeys(ctx)
	if err != nil {
		return nil, TranslateError(err)
	}
	keys := make([]LiveKey, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, LiveKey{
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
	return TranslateError(r.queries(ctx).MarkAPIKeysUsed(ctx, params))
}

func clientFromRow(row db.ApiClient) APIClient {
	return APIClient{
		ID:         uuid.UUID(row.ID.Bytes),
		Name:       row.Name,
		Role:       string(row.Role),
		DisabledAt: optionalTime(row.DisabledAt),
		DisabledBy: row.DisabledBy.String,
		CreatedAt:  row.CreatedAt.Time.UTC(),
		UpdatedAt:  row.UpdatedAt.Time.UTC(),
	}
}

func keyFromRow(row db.ApiKey) APIKey {
	return APIKey{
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
