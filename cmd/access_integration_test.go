//go:build integration

package cmd_test

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testbin"
	"github.com/mayckol/gofloat/internal/testdb"
)

// TC-6: invalid input writes nothing, a second disable keeps the first disabler, and no subcommand
// binds the server ports, which accessEnv holds taken.
func TestClientCreateAndDisableOnTheBinary(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	env := accessEnv(t, databaseURL)
	repo := database.NewAPIAccessRepository(pool)
	clientCountBeforeCreate := countRows(t, pool, "api_clients")

	stdout, stderr, exitCode := runCLI(t, env, "client", "create", "--name", "acme", "--role", "fleet_admin")

	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	clientCountAfterCreate := countRows(t, pool, "api_clients")
	require.Equal(t, clientCountBeforeCreate+1, clientCountAfterCreate, "creating acme must add exactly one client")
	acme, err := repo.ClientByName(t.Context(), "acme")
	require.NoError(t, err)
	assert.Equal(t, "fleet_admin", acme.Role)
	assert.Equal(t, uuid.Version(7), acme.ID.Version(), "the client id must be a UUIDv7")
	assert.Equal(t, fmt.Sprintf("created client acme with role fleet_admin and id %s\n", acme.ID), stdout)

	refusedCreates := []struct {
		name string
		args []string
	}{
		{"a duplicate name", []string{"--name", "acme", "--role", "viewer"}},
		{"an unknown role", []string{"--name", "other", "--role", "superuser"}},
		{"a name with capitals", []string{"--name", "Other", "--role", "viewer"}},
		{"a name with a space", []string{"--name", "other one", "--role", "viewer"}},
		{"no name", []string{"--role", "viewer"}},
	}
	for _, tt := range refusedCreates {
		t.Run("create refuses "+tt.name, func(t *testing.T) {
			stdout, stderr, exitCode := runCLI(t, env, append([]string{"client", "create"}, tt.args...)...)

			assert.Equal(t, 1, exitCode)
			assert.Empty(t, stdout)
			assert.Equal(t, "error", testbin.OneJSONLine(t, stderr)["level"])
			assert.Equal(t, clientCountAfterCreate, countRows(t, pool, "api_clients"), "a refused create must leave the client count unchanged")
			stored, err := repo.ClientByName(t.Context(), "acme")
			require.NoError(t, err)
			assert.Equal(t, acme, stored, "the existing client must not change")
		})
	}

	_, stderr, exitCode = runCLI(t, env, "client", "disable", "--name", "acme", "--by", "alice")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	disabled, err := repo.ClientByName(t.Context(), "acme")
	require.NoError(t, err)
	assert.Equal(t, "alice", disabled.DisabledBy)
	require.NotNil(t, disabled.DisabledAt)

	stdout, stderr, exitCode = runCLI(t, env, "client", "disable", "--name", "acme", "--by", "bob")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.Contains(t, stdout, "already disabled by alice")
	again, err := repo.ClientByName(t.Context(), "acme")
	require.NoError(t, err)
	assert.Equal(t, disabled, again, "a second disable must keep the first disabled_at and disabled_by")

	_, err = repo.CreateClient(t.Context(), uuid.New(), "beta", "viewer")
	require.NoError(t, err)
	refusedDisables := []struct {
		name string
		args []string
	}{
		{"an unknown name", []string{"--name", "ghost", "--by", "alice"}},
		{"an empty --by", []string{"--name", "beta", "--by", ""}},
		{"a blank --by", []string{"--name", "beta", "--by", " "}},
		{"no --by", []string{"--name", "beta"}},
	}
	for _, tt := range refusedDisables {
		t.Run("disable refuses "+tt.name, func(t *testing.T) {
			_, stderr, exitCode := runCLI(t, env, append([]string{"client", "disable"}, tt.args...)...)

			assert.Equal(t, 1, exitCode)
			assert.Equal(t, "error", testbin.OneJSONLine(t, stderr)["level"])
			beta, err := repo.ClientByName(t.Context(), "beta")
			require.NoError(t, err)
			assert.Nil(t, beta.DisabledAt, "beta must stay active")
		})
	}
}

// TC-7: the key is printed once on stdout, and only the SHA-256 of its 32 secret bytes is stored.
func TestKeyCreatePrintsTheKeyOnceAndStoresOnlyTheHashOfItsSecretBytes(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	createClient(t, pool, "acme")

	stdout, stderr, exitCode := runCLI(t, accessEnv(t, databaseURL), "key", "create", "--client", "acme")

	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	key, isOneLine := strings.CutSuffix(stdout, "\n")
	require.True(t, isOneLine && !strings.Contains(key, "\n"), "stdout must be exactly one line: %q", stdout)
	parsed, err := entity.ParseKey(key)
	require.NoError(t, err, "stdout is not a key: %q", stdout)
	stored, err := database.NewAPIAccessRepository(pool).KeyByID(t.Context(), parsed.KeyID)
	require.NoError(t, err)
	assert.Equal(t, sha256.Sum256(parsed.Secret[:]), stored.SecretHash, "secret_hash must be SHA-256 of the decoded secret bytes")
	wantStderr := fmt.Sprintf("key_id=%s expires_at=%s ", parsed.KeyID, stored.ExpiresAt.Format(time.RFC3339))
	assert.True(t, strings.HasPrefix(stderr, wantStderr), "stderr %q must start with %q", stderr, wantStderr)
	assert.Equal(t, 1, strings.Count(stderr, "\n"), "stderr must be one line: %q", stderr)

	var row string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT row_to_json(k)::text FROM api_keys k WHERE key_id = $1", parsed.KeyID).Scan(&row))
	secretText := key[len(key)-49 : len(key)-6]
	for _, secret := range []string{secretText, hex.EncodeToString(parsed.Secret[:])} {
		assert.NotContains(t, row, secret, "no column may hold the secret")
		assert.NotContains(t, stderr, secret)
	}
}

// TC-8, accepted: the TTL boundary is inclusive at 90 days, and the defaults are 90 days and live.
func TestKeyCreateSetsExpiresAtFromTheTTLAndTheEnv(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	env := accessEnv(t, databaseURL)
	createClient(t, pool, "acme")
	repo := database.NewAPIAccessRepository(pool)
	tests := []struct {
		name    string
		args    []string
		wantTTL time.Duration
		wantEnv string
	}{
		{"90 days", []string{"--ttl", "90d"}, 90 * 24 * time.Hour, "live"},
		{"2160 hours", []string{"--ttl", "2160h"}, 90 * 24 * time.Hour, "live"},
		{"no flag", nil, 90 * 24 * time.Hour, "live"},
		{"test env for an hour", []string{"--env", "test", "--ttl", "1h"}, time.Hour, "test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, stderr, exitCode := runCLI(t, env, append([]string{"key", "create", "--client", "acme"}, tt.args...)...)

			require.Equal(t, 0, exitCode, "stderr: %s", stderr)
			parsed, err := entity.ParseKey(strings.TrimSuffix(stdout, "\n"))
			require.NoError(t, err)
			stored, err := repo.KeyByID(t.Context(), parsed.KeyID)
			require.NoError(t, err)
			assert.Equal(t, tt.wantTTL, stored.ExpiresAt.Sub(stored.CreatedAt))
			assert.Equal(t, tt.wantEnv, stored.Env)
			assert.Equal(t, tt.wantEnv, parsed.Env)
		})
	}
}

// TC-8, refused: no key is printed or written.
func TestKeyCreateRefusesABadTTLEnvOrClient(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	env := accessEnv(t, databaseURL)
	createClient(t, pool, "acme")
	createClient(t, pool, "gone")
	_, _, err := database.NewAPIAccessRepository(pool).DisableClient(t.Context(), "gone", "alice")
	require.NoError(t, err)
	tests := []struct {
		name string
		args []string
	}{
		{"one second over 90 days", []string{"--client", "acme", "--ttl", "2160h1s"}},
		{"a zero TTL", []string{"--client", "acme", "--ttl", "0s"}},
		{"a negative TTL", []string{"--client", "acme", "--ttl", "-1h"}},
		{"fractional days", []string{"--client", "acme", "--ttl", "1.5d"}},
		{"a TTL that does not parse", []string{"--client", "acme", "--ttl", "abc"}},
		{"an unknown env", []string{"--client", "acme", "--env", "prod"}},
		{"an unknown client", []string{"--client", "ghost"}},
		{"a disabled client", []string{"--client", "gone"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, stderr, exitCode := runCLI(t, env, append([]string{"key", "create"}, tt.args...)...)

			assert.Equal(t, 1, exitCode)
			assert.Empty(t, stdout, "no key may be printed")
			assert.Equal(t, "error", testbin.OneJSONLine(t, stderr)["level"])
			assert.Equal(t, 0, countRows(t, pool, "api_keys"), "no key may be written")
		})
	}
}

// TC-9: --by works before and after the key_id, and a second revoke keeps the first revoker.
func TestKeyRevokeOnTheBinary(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	env := accessEnv(t, databaseURL)
	createClient(t, pool, "acme")
	repo := database.NewAPIAccessRepository(pool)
	first, second, untouched := createKey(t, pool, "acme"), createKey(t, pool, "acme"), createKey(t, pool, "acme")

	revokes := []struct {
		name  string
		keyID string
		args  []string
	}{
		{"--by after the key_id", first, []string{first, "--by", "alice"}},
		{"--by before the key_id", second, []string{"--by", "alice", second}},
	}
	for _, tt := range revokes {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr, exitCode := runCLI(t, env, append([]string{"key", "revoke"}, tt.args...)...)

			require.Equal(t, 0, exitCode, "stderr: %s", stderr)
			key, err := repo.KeyByID(t.Context(), tt.keyID)
			require.NoError(t, err)
			assert.Equal(t, "alice", key.RevokedBy)
			assert.NotNil(t, key.RevokedAt)
		})
	}

	revoked, err := repo.KeyByID(t.Context(), first)
	require.NoError(t, err)
	stdout, stderr, exitCode := runCLI(t, env, "key", "revoke", first, "--by", "bob")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.Contains(t, stdout, "already revoked by alice")
	again, err := repo.KeyByID(t.Context(), first)
	require.NoError(t, err)
	assert.Equal(t, revoked, again, "a second revoke must keep the first revoked_at and revoked_by")

	refused := []struct {
		name string
		args []string
	}{
		{"an unknown key_id", []string{"Zzzzzzzzzzzz", "--by", "alice"}},
		{"no --by", []string{untouched}},
		{"an empty --by", []string{untouched, "--by", ""}},
		{"no key_id", []string{"--by", "alice"}},
		{"two key_ids", []string{untouched, untouched, "--by", "alice"}},
	}
	for _, tt := range refused {
		t.Run("refuses "+tt.name, func(t *testing.T) {
			_, stderr, exitCode := runCLI(t, env, append([]string{"key", "revoke"}, tt.args...)...)

			assert.Equal(t, 1, exitCode)
			assert.Equal(t, "error", testbin.OneJSONLine(t, stderr)["level"])
			key, err := repo.KeyByID(t.Context(), untouched)
			require.NoError(t, err)
			assert.Nil(t, key.RevokedAt, "the key must stay active")
			assert.Equal(t, 3, countRows(t, pool, "api_keys"))
		})
	}
}

// TC-10: with the database unreachable, every subcommand fails fast with one JSON line that never
// holds the password, and an unknown subcommand names every command.
func TestAccessSubcommandsExitOneWithOneJSONLineAndNoPasswordWhenTheDatabaseIsUnreachable(t *testing.T) {
	password := "pw-" + rand.Text()
	env := []string{"DATABASE_URL=" + closedDatabaseURL(t, password)}
	for _, args := range [][]string{
		{"client", "create", "--name", "acme", "--role", "admin"},
		{"client", "disable", "--name", "acme", "--by", "alice"},
		{"key", "create", "--client", "acme"},
		{"key", "revoke", "Abc123def456", "--by", "alice"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			stdout, stderr, exitCode := runCLI(t, env, args...)

			assert.Equal(t, 1, exitCode)
			assert.Empty(t, stdout)
			line := testbin.OneJSONLine(t, stderr)
			assert.Equal(t, "error", line["level"])
			assert.Equal(t, strings.Join(args[:2], " "), line["msg"])
			assert.NotContains(t, stderr, password)
		})
	}
}

func TestAnUnknownAccessSubcommandExitsOneNamingEveryCommand(t *testing.T) {
	everyCommand := []string{
		"api healthcheck", "api migrate", "api client create", "api client disable", "api key create", "api key revoke",
	}
	for _, args := range [][]string{{"key", "rotate"}, {"client"}, {"migrate", "now"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			stdout, stderr, exitCode := runCLI(t, []string{"DATABASE_URL=" + closedDatabaseURL(t, "gofloat")}, args...)

			assert.Equal(t, 1, exitCode)
			assert.Empty(t, stdout)
			line := testbin.OneJSONLine(t, stderr)
			assert.Equal(t, "unknown command", line["msg"])
			for _, command := range everyCommand {
				assert.Contains(t, line["error"], command)
			}
		})
	}
}

// accessEnv returns the env of a subcommand on databaseURL, with HTTP_PORT and METRICS_PORT each
// on a port something else listens on: a subcommand that binds either one fails.
func accessEnv(t *testing.T, databaseURL string) []string {
	t.Helper()
	return []string{"DATABASE_URL=" + databaseURL, "HTTP_PORT=" + takenPort(t), "METRICS_PORT=" + takenPort(t)}
}

func takenPort(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return port
}

// runCLI runs the api binary with args and waits for it to exit.
func runCLI(t *testing.T, env []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	return testbin.StartBinary(t, apiPkg, t.TempDir(), env, args...).Wait(testbin.Bound)
}

func createClient(t *testing.T, pool *pgxpool.Pool, name string) {
	t.Helper()
	_, err := database.NewAPIAccessRepository(pool).CreateClient(t.Context(), uuid.New(), name, "admin")
	require.NoError(t, err)
}

// createKey issues a key to the client called clientName and returns its key_id.
func createKey(t *testing.T, pool *pgxpool.Pool, clientName string) string {
	t.Helper()
	access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
	_, key, err := access.CreateKey(t.Context(), service.NewKey{ClientName: clientName, Env: "live"})
	require.NoError(t, err)
	return key.KeyID
}

func countRows(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&count))
	return count
}
