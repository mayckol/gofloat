//go:build integration

package database_test

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/testdb"
)

// The helper applies the migrations through database.Migrate; the test then drives golang-migrate
// itself over the same embedded files, down to zero and up again.
func TestEmbeddedMigrationsGoDownToZeroAndUpAgain(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	latest := latestEmbeddedVersion(t)
	require.GreaterOrEqual(t, latest, uint(1), "no migration is embedded")

	source, err := iofs.New(database.Migrations, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", source, "pgx5"+strings.TrimPrefix(databaseURL, "postgres"))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	assertVersion(t, m, latest)

	require.NoError(t, m.Down(), "down to zero")
	_, _, err = m.Version()
	require.ErrorIs(t, err, migrate.ErrNilVersion, "a version is still applied after down")
	assert.Equal(t, []string{"schema_migrations"}, objectsInSchema(t, pool), "down left objects behind")

	require.NoError(t, m.Up(), "up again")
	assertVersion(t, m, latest)
}

func assertVersion(t *testing.T, m *migrate.Migrate, want uint) {
	t.Helper()
	version, dirty, err := m.Version()
	require.NoError(t, err)
	assert.Equal(t, want, version, "applied version")
	assert.False(t, dirty, "the version is dirty")
}

// latestEmbeddedVersion reads the highest NNNNNN prefix of the embedded up files.
func latestEmbeddedVersion(t *testing.T) uint {
	t.Helper()
	names, err := fs.Glob(database.Migrations, "*.up.sql")
	require.NoError(t, err)
	var latest uint
	for _, name := range names {
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseUint(prefix, 10, 64)
		require.NoError(t, err, "migration %s has no numeric prefix", name)
		latest = max(latest, uint(version))
	}
	return latest
}

// objectsInSchema lists what the current schema holds: relations other than indexes (an index
// goes with its table), types of their own (enums, domains), and functions.
func objectsInSchema(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		SELECT relname FROM pg_class
		WHERE relnamespace = current_schema()::regnamespace AND relkind <> 'i'
		UNION ALL
		SELECT typname FROM pg_type
		WHERE typnamespace = current_schema()::regnamespace AND typrelid = 0 AND typcategory <> 'A'
		UNION ALL
		SELECT proname FROM pg_proc
		WHERE pronamespace = current_schema()::regnamespace
		ORDER BY 1`)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return names
}
