//go:build integration

package service_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// A disable that commits after key create has looked the client up, and before it inserts the key,
// still stops the key: the insert waits for the disable and then refuses the client.
func TestCreateKeyRefusesAClientDisabledBetweenTheLookupAndTheInsert(t *testing.T) {
	pool, _ := testdb.New(t)
	access := service.NewAPIAccess(repository.NewAPIAccessRepository(pool))
	_, err := access.CreateClient(t.Context(), "acme", "viewer")
	require.NoError(t, err)

	disable, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = disable.Rollback(t.Context()) }()
	var disablePID int
	require.NoError(t, disable.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&disablePID))
	_, err = disable.Exec(t.Context(),
		"UPDATE api_clients SET disabled_at = now(), disabled_by = 'alice', updated_at = now() WHERE name = 'acme'")
	require.NoError(t, err)

	created := make(chan error, 1)
	go func() {
		_, _, err := access.CreateKey(t.Context(), service.NewKey{ClientName: "acme", Env: "live"})
		created <- err
	}()
	waitUntilBlockedBy(t, pool, disablePID, created)
	require.NoError(t, disable.Commit(t.Context()))

	err = <-created
	require.ErrorIs(t, err, apperr.ErrConflict)
	assert.EqualError(t, err, apperr.ErrConflict.Error()+`: client "acme" is disabled`)
	var keys int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM api_keys").Scan(&keys))
	assert.Zero(t, keys, "keys stored for the disabled client")
}

// waitUntilBlockedBy waits until a query waits on a lock that the backend pid holds. Key create
// finishing first means its insert did not wait for the disable in progress.
func waitUntilBlockedBy(t *testing.T, pool *pgxpool.Pool, pid int, created <-chan error) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case err := <-created:
			require.FailNow(t, "key create finished before the disable committed", "error: %v", err)
		case <-deadline:
			require.FailNow(t, "key create never waited for the disable in progress")
		case <-time.After(10 * time.Millisecond):
		}
		var blocked bool
		err := pool.QueryRow(t.Context(),
			"SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY (pg_blocking_pids(pid)))", pid).Scan(&blocked)
		require.NoError(t, err)
		if blocked {
			return
		}
	}
}
