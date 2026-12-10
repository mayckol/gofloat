//go:build integration

package repository_test

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
)

func TestIdempotencyKeysAreStoredReplayedAndCleanedUp(t *testing.T) {
	pool, _ := testdb.New(t)
	client := uuid.UUID{15: 31}
	_, err := pool.Exec(t.Context(), "INSERT INTO api_clients (id, name, role) VALUES ($1, 'keys', 'operator')", client)
	require.NoError(t, err)
	keys := repository.NewIdempotencyRepository(pool)
	tx := database.NewTxManager(pool)
	hash := sha256.Sum256([]byte(`{}`))
	key := func(name string) entity.IdempotencyKey {
		return entity.IdempotencyKey{Method: "POST", Path: "/api/v1/cargoes", Key: name, RequestHash: hash[:]}
	}
	answer := entity.Answer{Status: 201, Headers: map[string]string{"ETag": `"1"`, "Location": "/api/v1/cargoes/x"}, Body: []byte(`{"id": "x"}`)}
	start := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	claim := func(name string, at time.Time) (database.StoredKey, bool) {
		var stored database.StoredKey
		var claimed bool
		require.NoError(t, tx.WithTx(t.Context(), func(ctx context.Context) error {
			var err error
			if stored, claimed, err = keys.Claim(ctx, client, key(name), at); err != nil || !claimed {
				return err
			}
			return keys.Store(ctx, client, key(name), answer)
		}))
		return stored, claimed
	}

	_, claimed := claim("old", start)
	require.True(t, claimed)
	_, claimed = claim("new", start.Add(23*time.Hour))
	require.True(t, claimed)
	stored, claimed := claim("old", start.Add(time.Hour))
	require.False(t, claimed, "a live key is not claimed twice")
	assert.Equal(t, hash[:], stored.RequestHash)
	assert.Equal(t, answer, stored.Answer)

	maintenance := service.NewMaintenance(keys, repository.NewOutboxRepository(pool), time.Hour, func() time.Time { return start.Add(24 * time.Hour) })
	require.NoError(t, maintenance.Clean(t.Context()))
	var left []string
	rows, err := pool.Query(t.Context(), "SELECT key FROM idempotency_keys ORDER BY key")
	require.NoError(t, err)
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		left = append(left, name)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"new"}, left, "only the key that expired is deleted")
}
