//go:build integration

package testdb_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/testdb"
)

type migrationState struct {
	Version int64
	Dirty   bool
}

func TestEachCallGetsItsOwnMigratedSchemaDroppedAtTheEnd(t *testing.T) {
	latest := migrationState{Version: int64(testdb.LatestVersion(t))}
	// Alive through both subtests: it sees the whole database and stands for another test running at the same time.
	outside, _ := testdb.New(t)

	for _, name := range []string{"first", "second"} {
		var schema string
		t.Run(name, func(t *testing.T) {
			pool, databaseURL := testdb.New(t)
			schema = currentSchema(t, pool)
			assert.Equal(t, schema, schemaAt(t, databaseURL), "the DATABASE_URL points at another schema than the pool")

			var state migrationState
			require.NoError(t, pool.QueryRow(t.Context(), "SELECT version, dirty FROM schema_migrations").Scan(&state.Version, &state.Dirty))
			assert.Equal(t, latest, state, "migration state of schema %s", schema)

			// The same name in both subtests: a schema shared with the first subtest fails here with "already exists".
			_, err := pool.Exec(t.Context(), "CREATE TABLE created_here (id int)")
			require.NoError(t, err)
			var visibleOutside bool
			require.NoError(t, outside.QueryRow(t.Context(), "SELECT to_regclass('created_here') IS NOT NULL").Scan(&visibleOutside))
			assert.False(t, visibleOutside, "a table created in schema %s is visible from another test's schema", schema)
		})

		var schemaLeft bool
		require.NoError(t, outside.QueryRow(t.Context(), "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", schema).Scan(&schemaLeft))
		assert.False(t, schemaLeft, "schema %s of subtest %s is still there after it ended", schema, name)
	}
}

func TestCallsInOnePackageShareOneServer(t *testing.T) {
	first, _ := testdb.New(t)
	second, _ := testdb.New(t)

	assert.Equal(t, postmasterStart(t, first), postmasterStart(t, second), "the two calls reached different Postgres servers")
}

func TestStoppableComesBackOnTheSameURLWithItsData(t *testing.T) {
	latest := int64(testdb.LatestVersion(t))
	shared, _ := testdb.New(t)
	server := testdb.NewStoppable(t)

	conn, err := pgx.Connect(t.Context(), server.URL)
	require.NoError(t, err)
	var version int64
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT version FROM schema_migrations").Scan(&version))
	assert.Equal(t, latest, version, "migration version of the stoppable server")
	_, err = conn.Exec(t.Context(), "CREATE TABLE kept (id int); INSERT INTO kept VALUES (7)")
	require.NoError(t, err)
	require.NoError(t, conn.Close(t.Context()))

	server.Stop(t)
	_, err = pgx.Connect(t.Context(), server.URL)
	assert.Error(t, err, "a connection to the stopped server succeeded")
	assert.NoError(t, shared.Ping(t.Context()), "stopping the test's own server stopped the shared one")

	server.Start(t)
	conn, err = pgx.Connect(t.Context(), server.URL)
	require.NoError(t, err, "no connection on the same URL after Start")
	defer func() { _ = conn.Close(t.Context()) }()
	var kept int
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT id FROM kept").Scan(&kept), "the data written before Stop is gone")
	assert.Equal(t, 7, kept)
}

func postmasterStart(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var started time.Time
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT pg_postmaster_start_time()").Scan(&started))
	return started
}

func currentSchema(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var schema string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT current_schema()").Scan(&schema))
	return schema
}

func schemaAt(t *testing.T, databaseURL string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	require.NoError(t, err)
	defer func() { _ = conn.Close(t.Context()) }()
	var schema string
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT current_schema()").Scan(&schema))
	return schema
}
