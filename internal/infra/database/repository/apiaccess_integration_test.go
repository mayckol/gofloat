//go:build integration

package repository_test

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/testdb"
)

const apiAccessClientID = "0193a5b0-0000-7000-8000-000000000001"

// apiKeyColumns holds SQL literals for one api_keys row. The defaults make a valid row of the
// client apiAccessClientID that expires exactly 90 days after it was created.
type apiKeyColumns struct {
	keyID, env, clientID, secretHash, expiresAt, revokedAt, revokedBy string
}

func apiKeyInsert(change func(*apiKeyColumns)) string {
	columns := apiKeyColumns{
		keyID:      "'Abc123def456'",
		env:        "'live'",
		clientID:   "'" + apiAccessClientID + "'",
		secretHash: "decode(repeat('ab', 32), 'hex')",
		expiresAt:  "'2026-04-01T00:00:00Z'",
		revokedAt:  "NULL",
		revokedBy:  "NULL",
	}
	change(&columns)
	return fmt.Sprintf(`INSERT INTO api_keys
		(key_id, env, client_id, secret_hash, created_at, expires_at, updated_at, revoked_at, revoked_by)
		VALUES (%s, %s, %s, %s, '2026-01-01T00:00:00Z', %s, '2026-01-01T00:00:00Z', %s, %s)`,
		columns.keyID, columns.env, columns.clientID, columns.secretHash, columns.expiresAt,
		columns.revokedAt, columns.revokedBy)
}

func apiClientInsert(name, role string) string {
	return fmt.Sprintf("INSERT INTO api_clients (id, name, role) VALUES ('%s', '%s', '%s')", uuid.New(), name, role)
}

// TC-2: every row the CLI would never write is refused by the schema itself, with its SQLSTATE and
// constraint name. Each statement runs after a valid client apiAccessClientID named acme exists.
func TestAPIAccessSchemaRefusesRowsTheCLINeverWrites(t *testing.T) {
	tests := []struct {
		name           string
		sql            string
		wantCode       string
		wantConstraint string
	}{
		{name: "a key at exactly 90 days is stored", sql: apiKeyInsert(func(*apiKeyColumns) {})},
		{name: "a 64-character client name is stored", sql: apiClientInsert(strings.Repeat("a", 64), "viewer")},
		{
			name: "client name with upper case and underscore", sql: apiClientInsert("Acme_Corp", "viewer"),
			wantCode: "23514", wantConstraint: "api_clients_name_format",
		},
		{
			name: "65-character client name", sql: apiClientInsert(strings.Repeat("a", 65), "viewer"),
			wantCode: "23514", wantConstraint: "api_clients_name_format",
		},
		{
			name: "duplicate client name", sql: apiClientInsert("acme", "admin"),
			wantCode: "23505", wantConstraint: "api_clients_name_key",
		},
		{name: "unknown role", sql: apiClientInsert("other", "superuser"), wantCode: "22P02"},
		{
			name: "client disabled_at without disabled_by",
			sql: "INSERT INTO api_clients (id, name, role, disabled_at) " +
				"VALUES ('" + uuid.New().String() + "', 'other', 'viewer', now())",
			wantCode: "23514", wantConstraint: "api_clients_disabled_both_or_neither",
		},
		{
			name:     "key 1 µs over 90 days",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.expiresAt = "'2026-04-01T00:00:00.000001Z'" }),
			wantCode: "23514", wantConstraint: "api_keys_ttl_at_most_90_days",
		},
		{
			name:     "expires_at equal to created_at",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.expiresAt = "'2026-01-01T00:00:00Z'" }),
			wantCode: "23514", wantConstraint: "api_keys_expires_after_created",
		},
		{
			name:     "11-character key_id",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.keyID = "'Abc123def45'" }),
			wantCode: "23514", wantConstraint: "api_keys_key_id_format",
		},
		{
			name:     "key_id with a character outside base62",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.keyID = "'Abc123def45_'" }),
			wantCode: "23514", wantConstraint: "api_keys_key_id_format",
		},
		{
			name:     "31-byte secret hash",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.secretHash = "decode(repeat('ab', 31), 'hex')" }),
			wantCode: "23514", wantConstraint: "api_keys_secret_hash_size",
		},
		{
			name:     "revoked_at without revoked_by",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.revokedAt = "now()" }),
			wantCode: "23514", wantConstraint: "api_keys_revoked_both_or_neither",
		},
		{
			name:     "unknown client",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.clientID = "'" + uuid.New().String() + "'" }),
			wantCode: "23503", wantConstraint: "api_keys_client_id_fkey",
		},
		{
			name:     "env prod",
			sql:      apiKeyInsert(func(c *apiKeyColumns) { c.env = "'prod'" }),
			wantCode: "23514", wantConstraint: "api_keys_env_known",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, _ := testdb.New(t)
			_, err := pool.Exec(t.Context(), "INSERT INTO api_clients (id, name, role) VALUES ('"+apiAccessClientID+"', 'acme', 'viewer')")
			require.NoError(t, err)

			_, err = pool.Exec(t.Context(), tt.sql)

			if tt.wantCode == "" {
				require.NoError(t, err, tt.sql)
				return
			}
			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr, "stored: %s", tt.sql)
			assert.Equal(t, tt.wantCode, pgErr.Code, "SQLSTATE")
			assert.Equal(t, tt.wantConstraint, pgErr.ConstraintName, "constraint name")
		})
	}
}

func TestAPIAccessRepositoryCreatesAClientAndRefusesADuplicateName(t *testing.T) {
	repo := newAPIAccessRepository(t)
	id := uuid.Must(uuid.NewV7())

	created, err := repo.CreateClient(t.Context(), id, "acme", "fleet_admin")
	require.NoError(t, err)

	assert.Equal(t, id, created.ID, "id")
	assert.Equal(t, "acme", created.Name, "name")
	assert.Equal(t, "fleet_admin", created.Role, "role")
	assert.Nil(t, created.DisabledAt, "disabled_at of a new client")
	assert.Empty(t, created.DisabledBy, "disabled_by of a new client")
	read, err := repo.ClientByName(t.Context(), "acme")
	require.NoError(t, err)
	assert.Equal(t, created, read, "client read back by name")

	_, err = repo.CreateClient(t.Context(), uuid.Must(uuid.NewV7()), "acme", "viewer")
	require.ErrorIs(t, err, database.ErrUniqueViolation, "duplicate name")
	_, err = repo.ClientByName(t.Context(), "nobody")
	require.ErrorIs(t, err, database.ErrNotFound, "unknown name")
}

func TestAPIAccessRepositoryDisableClientKeepsTheFirstDisabler(t *testing.T) {
	repo := newAPIAccessRepository(t)
	created := createAPIAccessClient(t, repo, "acme", "viewer")

	first, disabledNow, err := repo.DisableClient(t.Context(), "acme", "alice")
	require.NoError(t, err)
	require.True(t, disabledNow, "the first disable reports no change")
	require.NotNil(t, first.DisabledAt, "disabled_at after the first disable")
	assert.Equal(t, "alice", first.DisabledBy, "disabled_by")
	assert.Equal(t, *first.DisabledAt, first.UpdatedAt, "updated_at moves with disabled_at")
	assert.True(t, first.UpdatedAt.After(created.UpdatedAt), "updated_at %v not after %v", first.UpdatedAt, created.UpdatedAt)

	again, disabledNow, err := repo.DisableClient(t.Context(), "acme", "bob")
	require.NoError(t, err)
	assert.False(t, disabledNow, "the second disable reports a change")
	assert.Equal(t, first, again, "the second disable overwrote the first")

	_, _, err = repo.DisableClient(t.Context(), "nobody", "alice")
	require.ErrorIs(t, err, database.ErrNotFound, "unknown name")
}

func TestAPIAccessRepositoryCreatesAKeyOfAKnownClientOnly(t *testing.T) {
	repo := newAPIAccessRepository(t)
	client := createAPIAccessClient(t, repo, "acme", "viewer")
	createdAt := time.Now().UTC().Truncate(time.Microsecond)
	newKey := database.NewAPIKey{
		KeyID:      "Abc123def456",
		Env:        "test",
		ClientID:   client.ID,
		SecretHash: sha256.Sum256([]byte("the 32 secret bytes of this key.")),
		CreatedAt:  createdAt,
		ExpiresAt:  createdAt.Add(90 * 24 * time.Hour),
	}

	created, err := repo.CreateKey(t.Context(), newKey)
	require.NoError(t, err)

	want := database.APIKey{
		KeyID:      newKey.KeyID,
		Env:        newKey.Env,
		ClientID:   client.ID,
		SecretHash: newKey.SecretHash,
		CreatedAt:  createdAt,
		ExpiresAt:  newKey.ExpiresAt,
		UpdatedAt:  createdAt,
	}
	assert.Equal(t, want, created, "stored key")
	read, err := repo.KeyByID(t.Context(), newKey.KeyID)
	require.NoError(t, err)
	assert.Equal(t, want, read, "key read back by key_id")

	newKey.KeyID, newKey.ClientID = "Xyz123def456", uuid.Must(uuid.NewV7())
	_, err = repo.CreateKey(t.Context(), newKey)
	require.ErrorIs(t, err, database.ErrNotFound, "key of an unknown client")
	_, err = repo.KeyByID(t.Context(), "Nokey0000000")
	require.ErrorIs(t, err, database.ErrNotFound, "unknown key_id")
}

func TestAPIAccessRepositoryRevokeKeyKeepsTheFirstRevoker(t *testing.T) {
	repo := newAPIAccessRepository(t)
	client := createAPIAccessClient(t, repo, "acme", "viewer")
	created := createAPIAccessKey(t, repo, client.ID, "Abc123def456", time.Now().Add(-time.Hour), 24*time.Hour)

	first, revokedNow, err := repo.RevokeKey(t.Context(), "Abc123def456", "alice")
	require.NoError(t, err)
	require.True(t, revokedNow, "the first revoke reports no change")
	require.NotNil(t, first.RevokedAt, "revoked_at after the first revoke")
	assert.Equal(t, "alice", first.RevokedBy, "revoked_by")
	assert.Equal(t, *first.RevokedAt, first.UpdatedAt, "updated_at moves with revoked_at")
	assert.True(t, first.UpdatedAt.After(created.UpdatedAt), "updated_at %v not after %v", first.UpdatedAt, created.UpdatedAt)

	again, revokedNow, err := repo.RevokeKey(t.Context(), "Abc123def456", "bob")
	require.NoError(t, err)
	assert.False(t, revokedNow, "the second revoke reports a change")
	assert.Equal(t, first, again, "the second revoke overwrote the first")

	_, _, err = repo.RevokeKey(t.Context(), "Nokey0000000", "alice")
	require.ErrorIs(t, err, database.ErrNotFound, "unknown key_id")
}

func TestAPIAccessRepositoryListLiveKeysLeavesOutRevokedExpiredAndDisabledClientKeys(t *testing.T) {
	repo := newAPIAccessRepository(t)
	acme := createAPIAccessClient(t, repo, "acme", "operator")
	gone := createAPIAccessClient(t, repo, "gone", "admin")
	now := time.Now()
	live := createAPIAccessKey(t, repo, acme.ID, "Live00000001", now.Add(-time.Hour), 24*time.Hour)
	createAPIAccessKey(t, repo, acme.ID, "Revoked00001", now.Add(-time.Hour), 24*time.Hour)
	createAPIAccessKey(t, repo, acme.ID, "Expired00001", now.Add(-2*time.Hour), time.Hour)
	createAPIAccessKey(t, repo, gone.ID, "Disabled0001", now.Add(-time.Hour), 24*time.Hour)
	_, _, err := repo.RevokeKey(t.Context(), "Revoked00001", "alice")
	require.NoError(t, err)
	_, _, err = repo.DisableClient(t.Context(), "gone", "alice")
	require.NoError(t, err)

	keys, err := repo.ListLiveKeys(t.Context())
	require.NoError(t, err)

	assert.Equal(t, []database.LiveKey{{
		KeyID:      "Live00000001",
		Env:        "live",
		ClientID:   acme.ID,
		ClientName: "acme",
		Role:       "operator",
		SecretHash: live.SecretHash,
		ExpiresAt:  live.ExpiresAt,
	}}, keys)
}

func TestAPIAccessRepositoryMarkKeysUsedKeepsTheLatestUseAndLeavesUpdatedAtAlone(t *testing.T) {
	repo := newAPIAccessRepository(t)
	client := createAPIAccessClient(t, repo, "acme", "viewer")
	createdAt := time.Now().Add(-time.Hour)
	for _, keyID := range []string{"KeyA00000000", "KeyB00000000", "KeyC00000000"} {
		createAPIAccessKey(t, repo, client.ID, keyID, createdAt, 24*time.Hour)
	}
	used := time.Now().UTC().Truncate(time.Microsecond)
	earlier, later := used.Add(-time.Minute), used.Add(time.Minute)

	require.NoError(t, repo.MarkKeysUsed(t.Context(), map[string]time.Time{"KeyA00000000": used, "KeyC00000000": used}))
	require.NoError(t, repo.MarkKeysUsed(t.Context(), map[string]time.Time{
		"KeyA00000000": earlier, // another replica's older batch arriving late
		"KeyC00000000": later,
		"Unknown00000": later,
	}))

	wantLastUsed := map[string]*time.Time{"KeyA00000000": &used, "KeyB00000000": nil, "KeyC00000000": &later}
	for keyID, want := range wantLastUsed {
		key, err := repo.KeyByID(t.Context(), keyID)
		require.NoError(t, err)
		assert.Equal(t, want, key.LastUsedAt, "last_used_at of %s", keyID)
		assert.Equal(t, key.CreatedAt, key.UpdatedAt, "updated_at of %s changed", keyID)
	}
}

func newAPIAccessRepository(t *testing.T) *repository.APIAccessRepository {
	t.Helper()
	pool, _ := testdb.New(t)
	return repository.NewAPIAccessRepository(pool)
}

func createAPIAccessClient(t *testing.T, repo *repository.APIAccessRepository, name, role string) database.APIClient {
	t.Helper()
	client, err := repo.CreateClient(t.Context(), uuid.Must(uuid.NewV7()), name, role)
	require.NoError(t, err)
	return client
}

func createAPIAccessKey(t *testing.T, repo *repository.APIAccessRepository, clientID uuid.UUID, keyID string,
	createdAt time.Time, ttl time.Duration,
) database.APIKey {
	t.Helper()
	key, err := repo.CreateKey(t.Context(), database.NewAPIKey{
		KeyID:      keyID,
		Env:        "live",
		ClientID:   clientID,
		SecretHash: sha256.Sum256([]byte(keyID)),
		CreatedAt:  createdAt,
		ExpiresAt:  createdAt.Add(ttl),
	})
	require.NoError(t, err)
	return key
}
