//go:build integration

package database_test

import (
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
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/pkg/apperr"
)

const (
	catalogAuthorID   = "019af0d0-0000-7000-8000-000000000020"
	catalogAuthorName = "system-logistics-sites-catalog"
)

// The helper applies the migrations through database.Migrate; the test then drives golang-migrate
// itself over the same embedded files, down to zero and up again.
func TestEmbeddedMigrationsGoDownToZeroAndUpAgain(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	latest := testdb.LatestVersion(t)
	require.GreaterOrEqual(t, latest, uint(1), "no migration is embedded")

	m := embeddedMigrator(t, databaseURL)
	assertVersion(t, m, latest)

	require.NoError(t, m.Down(), "down to zero")
	_, _, err := m.Version()
	require.ErrorIs(t, err, migrate.ErrNilVersion, "a version is still applied after down")
	assert.Equal(t, []string{"schema_migrations"}, objectsInSchema(t, pool), "down left objects behind")

	require.NoError(t, m.Up(), "up again")
	assertVersion(t, m, latest)
	assertSeaportCatalog(t, pool)
}

func embeddedMigrator(t *testing.T, databaseURL string) *migrate.Migrate {
	t.Helper()
	source, err := iofs.New(database.Migrations, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", source, "pgx5"+strings.TrimPrefix(databaseURL, "postgres"))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	return m
}

func preLogisticsSitesDB(t *testing.T) (*pgxpool.Pool, *migrate.Migrate, string) {
	t.Helper()
	pool, databaseURL := testdb.New(t)
	m := embeddedMigrator(t, databaseURL)
	require.NoError(t, m.Down(), "clear the logistics site author before setting up the upgrade")
	require.NoError(t, m.Migrate(2), "apply the pre-catalog schema")
	return pool, m, databaseURL
}

func TestLogisticsSitesMigrationInstallsCatalogAndRetainsKeylessAuthorOnDown(t *testing.T) {
	pool, m, _ := preLogisticsSitesDB(t)
	repo := database.NewAPIAccessRepository(pool)
	access := service.NewAPIAccess(repo)
	customer, err := access.CreateClient(t.Context(), "cargo-partner", "operator")
	require.NoError(t, err)
	_, key, err := access.CreateKey(t.Context(), service.NewKey{ClientName: customer.Name, Env: "test"})
	require.NoError(t, err)
	originalObjects := objectsInSchema(t, pool)

	require.NoError(t, m.Migrate(3))
	assertVersion(t, m, 3)
	assertSeaportCatalog(t, pool)
	author := assertKeylessCatalogAuthor(t, pool)

	require.NoError(t, m.Steps(-1))
	assertVersion(t, m, 2)
	assert.Equal(t, originalObjects, objectsInSchema(t, pool), "Logistics site objects after single-step down")
	assert.Equal(t, author, assertKeylessCatalogAuthor(t, pool), "author after single-step down")

	require.NoError(t, m.Migrate(3))
	assertVersion(t, m, 3)
	assertSeaportCatalog(t, pool)
	assert.Equal(t, author, assertKeylessCatalogAuthor(t, pool), "author after re-up")
	storedClient, err := repo.ClientByName(t.Context(), customer.Name)
	require.NoError(t, err)
	assert.Equal(t, customer, storedClient, "pre-existing client")
	storedKey, err := repo.KeyByID(t.Context(), key.KeyID)
	require.NoError(t, err)
	assert.Equal(t, key, storedKey, "pre-existing key")
}

func assertKeylessCatalogAuthor(t *testing.T, pool *pgxpool.Pool) database.APIClient {
	t.Helper()
	repo := database.NewAPIAccessRepository(pool)
	author, err := repo.ClientByName(t.Context(), catalogAuthorName)
	require.NoError(t, err)
	assert.Equal(t, catalogAuthorID, author.ID.String())
	assert.Equal(t, "viewer", author.Role)
	assert.NotNil(t, author.DisabledAt)
	assert.NotEmpty(t, author.DisabledBy)

	credential, key, err := service.NewAPIAccess(repo).CreateKey(t.Context(), service.NewKey{
		ClientName: catalogAuthorName, Env: "test",
	})
	assert.ErrorIs(t, err, apperr.ErrConflict)
	assert.Empty(t, credential)
	assert.Equal(t, database.APIKey{}, key)
	var count int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM api_keys WHERE client_id = $1", catalogAuthorID).Scan(&count))
	assert.Zero(t, count, "stored keys for the catalog author")
	return author
}

func assertSeaportCatalog(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	// Reference points in each port or its terminal area, expressed in decimal degrees.
	type port struct {
		Code, Name          string
		Latitude, Longitude float64
	}
	want := []port{
		{"AUMEL", "Melbourne", -37.841, 144.908},
		{"BEANR", "Antwerp", 51.280, 4.329},
		{"BRSSZ", "Santos", -23.959, -46.308},
		{"CAVAN", "Vancouver", 49.289, -123.104},
		{"CNSHA", "Shanghai", 30.630, 122.065},
		{"CNYTN", "Yantian", 22.571, 114.274},
		{"DEHAM", "Hamburg", 53.525, 9.939},
		{"ESVLC", "Valencia", 39.442, -0.319},
		{"GBFXT", "Felixstowe", 51.945, 1.312},
		{"HKHKG", "Hong Kong", 22.335, 114.126},
		{"INNSA", "Nhava Sheva", 18.950, 72.949},
		{"JPYOK", "Yokohama", 35.449, 139.677},
		{"KRPUS", "Busan", 35.078, 128.793},
		{"MAPTM", "Tanger Med", 35.890, -5.503},
		{"MYTPP", "Tanjung Pelepas", 1.359, 103.554},
		{"NLRTM", "Rotterdam", 51.956, 4.055},
		{"SGSIN", "Singapore", 1.265, 103.817},
		{"USLAX", "Los Angeles", 33.739, -118.265},
		{"USNYC", "New York", 40.665, -74.141},
		{"ZADUR", "Durban", -29.877, 31.031},
	}
	rows, err := pool.Query(t.Context(), "SELECT code, name, latitude, longitude FROM logistics_sites ORDER BY code")
	require.NoError(t, err)
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[port])
	require.NoError(t, err)
	assert.Equal(t, want, got, "migration-only catalog")

	var invalid int
	err = pool.QueryRow(t.Context(), `
		SELECT count(*) FROM logistics_sites
		WHERE unlocode IS DISTINCT FROM code OR kind <> 'seaport' OR owner_client_id IS NOT NULL
			OR version <> 1 OR deactivated_at IS NOT NULL OR deactivated_by IS NOT NULL
			OR created_by <> $1 OR updated_by <> $1 OR created_at IS DISTINCT FROM updated_at
	`, catalogAuthorID).Scan(&invalid)
	require.NoError(t, err)
	assert.Zero(t, invalid, "catalog rows with incorrect state, ownership or audit data")
}

func TestLogisticsSitesMigrationRejectsReservedAuthorCollisions(t *testing.T) {
	for _, tt := range []struct {
		name, clientID, clientName string
		disabledAt, disabledBy     any
	}{
		{name: "reserved ID only", clientID: catalogAuthorID, clientName: "another-client"},
		{name: "reserved name only", clientID: "019af0d0-0000-7000-8000-000000000021", clientName: catalogAuthorName},
		{
			name: "matching identity without provenance", clientID: catalogAuthorID, clientName: catalogAuthorName,
			disabledAt: "2026-01-01T00:00:00Z", disabledBy: "migration:000003_logistics_sites",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, _, databaseURL := preLogisticsSitesDB(t)
			access := service.NewAPIAccess(database.NewAPIAccessRepository(pool))
			customer, err := access.CreateClient(t.Context(), "existing-customer", "operator")
			require.NoError(t, err)
			_, _, err = access.CreateKey(t.Context(), service.NewKey{ClientName: customer.Name, Env: "test"})
			require.NoError(t, err)
			_, err = pool.Exec(t.Context(), `
				INSERT INTO api_clients (id, name, role, disabled_at, disabled_by)
				VALUES ($1, $2, 'viewer', $3::text::timestamptz, $4)
			`, tt.clientID, tt.clientName, tt.disabledAt, tt.disabledBy)
			require.NoError(t, err)
			exec(t, pool, `
				INSERT INTO api_keys (key_id, env, client_id, secret_hash, created_at, expires_at, updated_at)
				SELECT 'CollisionKey', 'test', id, decode(repeat('00', 32), 'hex'), now(), now() + interval '1 day', now()
				FROM api_clients WHERE name <> 'existing-customer' AND disabled_at IS NULL
			`)
			clients := jsonRows(t, pool, "SELECT to_jsonb(c)::text FROM api_clients c ORDER BY id")
			keys := jsonRows(t, pool, "SELECT to_jsonb(k)::text FROM api_keys k ORDER BY key_id")
			objects := objectsInSchema(t, pool)

			_, err = database.Migrate(t.Context(), databaseURL)
			require.ErrorContains(t, err, "duplicate key value")

			assert.Equal(t, objects, objectsInSchema(t, pool), "schema after collision")
			assert.Equal(t, clients, jsonRows(t, pool, "SELECT to_jsonb(c)::text FROM api_clients c ORDER BY id"))
			assert.Equal(t, keys, jsonRows(t, pool, "SELECT to_jsonb(k)::text FROM api_keys k ORDER BY key_id"))
		})
	}
}

func TestLogisticsSitesMigrationRollsBackAuthorAndSchemaAfterLateFailure(t *testing.T) {
	pool, m, databaseURL := preLogisticsSitesDB(t)
	exec(t, pool, "CREATE TABLE logistics_sites_owner_code_idx (id integer)")
	objects := objectsInSchema(t, pool)

	_, err := database.Migrate(t.Context(), databaseURL)
	require.ErrorContains(t, err, `relation "logistics_sites_owner_code_idx" already exists`)

	assert.Equal(t, objects, objectsInSchema(t, pool), "schema after index creation failed")
	assert.Empty(t, jsonRows(t, pool, "SELECT to_jsonb(c)::text FROM api_clients c"), "failed migration leaked an author")

	exec(t, pool, "DROP TABLE logistics_sites_owner_code_idx")
	require.NoError(t, m.Force(2), "clear the failed migration marker")
	require.NoError(t, m.Migrate(3), "retry after removing the conflicting object")
	assertSeaportCatalog(t, pool)
}

func TestLogisticsSitesConstraintsRejectInvalidDirectWrites(t *testing.T) {
	pool, _ := testdb.New(t)
	var kinds []string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT enum_range(NULL::logistics_site_kind)::text[]").Scan(&kinds))
	assert.Equal(t, []string{"seaport", "airport", "terminal", "warehouse", "depot"}, kinds)

	_, err := pool.Exec(t.Context(), `
		INSERT INTO logistics_sites (code, unlocode, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
		VALUES ('TST-01', 'XXTRM', 'Test Terminal', 'terminal', 90, -180, $1, $1, $1)
	`, catalogAuthorID)
	require.NoError(t, err, "valid active row at coordinate boundaries")
	const allLogisticsSites = "SELECT to_jsonb(p)::text FROM logistics_sites p ORDER BY code"
	before := jsonRows(t, pool, allLogisticsSites)

	for _, tt := range []struct {
		name, sql, state, constraint string
	}{
		{"short code", "INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by) SELECT 'AB', 'Other Terminal', kind, latitude, longitude, owner_client_id, created_by, updated_by FROM logistics_sites WHERE code = 'TST-01'", "23514", "logistics_sites_code_format"},
		{"lowercase code", "INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by) SELECT 'lower', 'Other Terminal', kind, latitude, longitude, owner_client_id, created_by, updated_by FROM logistics_sites WHERE code = 'TST-01'", "23514", "logistics_sites_code_format"},
		{"duplicate code", "INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by) SELECT code, 'Other Terminal', kind, latitude, longitude, owner_client_id, created_by, updated_by FROM logistics_sites WHERE code = 'TST-01'", "23505", "logistics_sites_pkey"},
		{"immutable code", "UPDATE logistics_sites SET code = 'TST-02' WHERE code = 'TST-01'", "23514", "logistics_sites_code_immutable"},
		{"invalid UN/LOCODE", "UPDATE logistics_sites SET unlocode = 'BR0SS' WHERE code = 'TST-01'", "23514", "logistics_sites_unlocode_format"},
		{"missing public UN/LOCODE", "UPDATE logistics_sites SET unlocode = NULL WHERE code = 'BRSSZ'", "23514", "logistics_sites_public_code_matches_unlocode"},
		{"mismatched public UN/LOCODE", "UPDATE logistics_sites SET unlocode = 'XXTRM' WHERE code = 'BRSSZ'", "23514", "logistics_sites_public_code_matches_unlocode"},
		{"invalid kind", "UPDATE logistics_sites SET kind = 'station' WHERE code = 'TST-01'", "22P02", ""},
		{"missing kind", "UPDATE logistics_sites SET kind = NULL WHERE code = 'TST-01'", "23502", ""},
		{"missing name", "UPDATE logistics_sites SET name = NULL WHERE code = 'TST-01'", "23502", ""},
		{"oversized active name", "UPDATE logistics_sites SET name = repeat('港', 201) WHERE code = 'TST-01'", "23514", "logistics_sites_name_length"},
		{"oversized inactive name", "UPDATE logistics_sites SET name = repeat('港', 201), deactivated_at = now(), deactivated_by = created_by WHERE code = 'TST-01'", "23514", "logistics_sites_name_length"},
		{"null latitude", "UPDATE logistics_sites SET latitude = NULL WHERE code = 'TST-01'", "23502", ""},
		{"null longitude", "UPDATE logistics_sites SET longitude = NULL WHERE code = 'TST-01'", "23502", ""},
		{"latitude out of range", "UPDATE logistics_sites SET latitude = 90.000001 WHERE code = 'TST-01'", "23514", "logistics_sites_latitude_range"},
		{"longitude out of range", "UPDATE logistics_sites SET longitude = -180.000001 WHERE code = 'TST-01'", "23514", "logistics_sites_longitude_range"},
		{"unknown owner", "UPDATE logistics_sites SET owner_client_id = '00000000-0000-0000-0000-000000000001' WHERE code = 'TST-01'", "23503", "logistics_sites_owner_client_id_fkey"},
		{"active case-only name collision", "UPDATE logistics_sites SET name = 'santos' WHERE code = 'TST-01'", "23505", "logistics_sites_active_name_key"},
		{"null creator", "UPDATE logistics_sites SET created_by = NULL WHERE code = 'TST-01'", "23502", ""},
		{"null updater", "UPDATE logistics_sites SET updated_by = NULL WHERE code = 'TST-01'", "23502", ""},
		{"unknown creator", "UPDATE logistics_sites SET created_by = '00000000-0000-0000-0000-000000000001' WHERE code = 'TST-01'", "23503", "logistics_sites_created_by_fkey"},
		{"unknown updater", "UPDATE logistics_sites SET updated_by = '00000000-0000-0000-0000-000000000001' WHERE code = 'TST-01'", "23503", "logistics_sites_updated_by_fkey"},
		{"unknown deactivator", "UPDATE logistics_sites SET deactivated_at = now(), deactivated_by = '00000000-0000-0000-0000-000000000001' WHERE code = 'TST-01'", "23503", "logistics_sites_deactivated_by_fkey"},
		{"deactivation time only", "UPDATE logistics_sites SET deactivated_at = now() WHERE code = 'TST-01'", "23514", "logistics_sites_deactivated_both_or_neither"},
		{"deactivator only", "UPDATE logistics_sites SET deactivated_by = created_by WHERE code = 'TST-01'", "23514", "logistics_sites_deactivated_both_or_neither"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := pool.Exec(t.Context(), tt.sql)
			assertPgError(t, err, tt.state, tt.constraint)
			assert.Equal(t, before, jsonRows(t, pool, allLogisticsSites), "rejected write changed the catalog")
		})
	}

	exec(t, pool, `
		UPDATE logistics_sites SET name = 'santos', deactivated_at = '2026-01-02T03:04:05Z', deactivated_by = created_by
		WHERE code = 'TST-01'
	`)
	var name, deactivatedBy string
	var inactive bool
	err = pool.QueryRow(t.Context(), `
		SELECT name, deactivated_by::text, deactivated_at = '2026-01-02T03:04:05Z'
		FROM logistics_sites WHERE code = 'TST-01'
	`).Scan(&name, &deactivatedBy, &inactive)
	require.NoError(t, err)
	assert.Equal(t, "santos", name, "an inactive row may reuse an active name")
	assert.Equal(t, catalogAuthorID, deactivatedBy)
	assert.True(t, inactive, "deactivation timestamp")
}

func jsonRows(t *testing.T, pool *pgxpool.Pool, sql string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), sql)
	require.NoError(t, err)
	result, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return result
}

func assertVersion(t *testing.T, m *migrate.Migrate, want uint) {
	t.Helper()
	version, dirty, err := m.Version()
	require.NoError(t, err)
	assert.Equal(t, want, version, "applied version")
	assert.False(t, dirty, "the version is dirty")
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
