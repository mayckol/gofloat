//go:build integration

package database_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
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
	latest := testdb.LatestVersion(t)
	require.GreaterOrEqual(t, latest, uint(1), "no migration is embedded")

	m := openEmbeddedMigrator(t, databaseURL)

	assertVersion(t, m, latest)

	require.NoError(t, m.Down(), "down to zero")
	_, _, err := m.Version()
	require.ErrorIs(t, err, migrate.ErrNilVersion, "a version is still applied after down")
	assert.Equal(t, []string{"schema_migrations"}, objectsInSchema(t, pool), "down left objects behind")

	require.NoError(t, m.Up(), "up again")
	assertVersion(t, m, latest)
}

func TestCargoMigrationRoundTripsWithWave21Data(t *testing.T) {
	pool, databaseURL := testdb.New(t)
	m := openEmbeddedMigrator(t, databaseURL)
	require.NoError(t, m.Migrate(4))
	assertVersion(t, m, 4)
	baselineObjects := objectsInSchema(t, pool)
	require.Subset(t, baselineObjects, []string{"vessels", "vessel_positions"})
	require.NotContains(t, baselineObjects, "cargoes")
	require.NotContains(t, baselineObjects, "cargo_status")
	seedCargoMigrationFixtures(t, pool)
	exec(t, pool, `INSERT INTO vessel_positions
		(id, vessel_id, latitude, longitude, facility_code, recorded_at, created_by)
		SELECT '019af0d0-0000-7000-8000-000000000201', id, latitude, longitude, facility_code, created_at, created_by
		FROM vessels WHERE id = '019af0d0-0000-7000-8000-000000000101'`)
	baselineRows := cargoPrerequisiteRows(t, pool)

	require.NoError(t, m.Steps(1), "upgrade from populated Wave 2.1")
	assertVersion(t, m, 5)
	assertCargoSchema(t, pool)
	assert.JSONEq(t, baselineRows, cargoPrerequisiteRows(t, pool), "upgrade changed Wave 2.1 rows")
	_, err := pool.Exec(t.Context(), insertMigrationCargo, cargoInsertArgs("019af0d0-0000-7000-8000-000000000301"))
	require.NoError(t, err, "populate the cargo table before rollback")

	require.NoError(t, m.Steps(-1), "roll back cargo migration")
	assertVersion(t, m, 4)
	assert.Equal(t, baselineObjects, objectsInSchema(t, pool), "rollback changed Wave 2.1 objects or left cargo objects behind")
	assert.JSONEq(t, baselineRows, cargoPrerequisiteRows(t, pool), "rollback changed Wave 2.1 rows")

	require.NoError(t, m.Steps(1), "reapply cargo migration")
	assertVersion(t, m, 5)
	assertCargoSchema(t, pool)
	assert.JSONEq(t, baselineRows, cargoPrerequisiteRows(t, pool), "reapply changed Wave 2.1 rows")
	var cargoCount int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM cargoes").Scan(&cargoCount))
	assert.Zero(t, cargoCount, "reapply should create an empty cargo table")
}

func TestCargoDirectWrites(t *testing.T) {
	pool, _ := testdb.New(t)
	seedCargoMigrationFixtures(t, pool)

	const cargoID = "019af0d0-0000-7000-8000-000000000301"
	for _, tt := range []struct {
		name string
		id   string
		args pgx.StrictNamedArgs
	}{
		{name: "coordinate only", id: cargoID},
		{
			name: "named with opposite bounds", id: "019af0d0-0000-7000-8000-000000000302",
			args: pgx.StrictNamedArgs{
				"origin_latitude": "90", "origin_longitude": "180", "origin_facility_code": "TEST-DOCK",
				"destination_latitude": "-90", "destination_longitude": "-180", "destination_facility_code": "NLRTM",
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := cargoInsertArgs(tt.id)
			maps.Copy(args, tt.args)
			_, err := pool.Exec(t.Context(), insertMigrationCargo, args)
			require.NoError(t, err, "store inclusive coordinate bounds")
		})
	}

	for _, tt := range []struct {
		name       string
		args       pgx.StrictNamedArgs
		code       string
		constraint string
	}{
		{"empty description", pgx.StrictNamedArgs{"description": ""}, "23514", "cargoes_description_length"},
		{"oversized description", pgx.StrictNamedArgs{"description": strings.Repeat("é", 501)}, "23514", "cargoes_description_length"},
		{"zero weight", pgx.StrictNamedArgs{"weight": "0"}, "23514", "cargoes_weight_positive"},
		{"negative weight", pgx.StrictNamedArgs{"weight": "-0.001"}, "23514", "cargoes_weight_positive"},
		{"NaN weight", pgx.StrictNamedArgs{"weight": "NaN"}, "23514", "cargoes_weight_positive"},
		{"missing vessel", pgx.StrictNamedArgs{"vessel_id": uuid.Nil.String()}, "23503", "cargoes_vessel_id_fkey"},
		{"missing owner client", pgx.StrictNamedArgs{"owner_client_id": uuid.Nil.String()}, "23503", "cargoes_owner_client_id_fkey"},
		{"missing creator client", pgx.StrictNamedArgs{"created_by": uuid.Nil.String()}, "23503", "cargoes_created_by_fkey"},
		{"missing updater client", pgx.StrictNamedArgs{"updated_by": uuid.Nil.String()}, "23503", "cargoes_updated_by_fkey"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := cargoInsertArgs(uuid.NewString())
			maps.Copy(args, tt.args)
			_, err := pool.Exec(t.Context(), insertMigrationCargo, args)
			assertPgError(t, err, tt.code, tt.constraint)
		})
	}
	for _, endpoint := range []string{"origin", "destination"} {
		t.Run(endpoint, func(t *testing.T) {
			assertRejectedCargoEndpoints(t, pool, endpoint)
		})
	}

	_, err := pool.Exec(t.Context(), `UPDATE cargoes
		SET owner_client_id = '019af0d0-0000-7000-8000-000000000002' WHERE id = $1`, cargoID)
	assertPgError(t, err, "23514", "cargoes_owner_immutable")
	var owner, description string
	err = pool.QueryRow(t.Context(), `UPDATE cargoes SET description = 'Updated freight' WHERE id = $1
		RETURNING owner_client_id::text, description`, cargoID).Scan(&owner, &description)
	require.NoError(t, err, "edit a booking while keeping its owner")
	assert.Equal(t, "019af0d0-0000-7000-8000-000000000001", owner)
	assert.Equal(t, "Updated freight", description)

	_, err = pool.Exec(t.Context(), "DELETE FROM vessels WHERE id = '019af0d0-0000-7000-8000-000000000101'")
	assertPgError(t, err, "23001", "cargoes_vessel_id_fkey")
}

func assertRejectedCargoEndpoints(t *testing.T, pool *pgxpool.Pool, endpoint string) {
	t.Helper()
	lat, lon, code := endpoint+"_latitude", endpoint+"_longitude", endpoint+"_facility_code"
	for _, tt := range []struct {
		name       string
		args       pgx.StrictNamedArgs
		code       string
		constraint string
	}{
		{"empty", pgx.StrictNamedArgs{lat: nil, lon: nil}, "23514", endpoint + "_coordinates_required"},
		{"named without coordinates", pgx.StrictNamedArgs{lat: nil, lon: nil, code: "TEST-DOCK"}, "23514", endpoint + "_coordinates_required"},
		{"missing latitude", pgx.StrictNamedArgs{lat: nil}, "23514", endpoint + "_coordinates_both_or_neither"},
		{"missing longitude", pgx.StrictNamedArgs{lon: nil}, "23514", endpoint + "_coordinates_both_or_neither"},
		{"latitude too low", pgx.StrictNamedArgs{lat: "-90.000001"}, "23514", endpoint + "_latitude_range"},
		{"latitude too high", pgx.StrictNamedArgs{lat: "90.000001"}, "23514", endpoint + "_latitude_range"},
		{"longitude too low", pgx.StrictNamedArgs{lon: "-180.000001"}, "23514", endpoint + "_longitude_range"},
		{"longitude too high", pgx.StrictNamedArgs{lon: "180.000001"}, "23514", endpoint + "_longitude_range"},
		{"unknown facility", pgx.StrictNamedArgs{code: "NOT-A-FACILITY"}, "23503", endpoint + "_facility_code_fkey"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := cargoInsertArgs(uuid.NewString())
			maps.Copy(args, tt.args)
			_, err := pool.Exec(t.Context(), insertMigrationCargo, args)
			assertPgError(t, err, tt.code, "cargoes_"+tt.constraint)
		})
	}
}

const insertMigrationCargo = `INSERT INTO cargoes
	(id, description, weight_tonnes, vessel_id, owner_client_id, created_at, created_by, updated_at, updated_by,
	 origin_latitude, origin_longitude, origin_facility_code,
	 destination_latitude, destination_longitude, destination_facility_code)
	VALUES (@id::text::uuid, @description, @weight::text::numeric, @vessel_id::text::uuid, @owner_client_id::text::uuid,
	        now(), @created_by::text::uuid, now(), @updated_by::text::uuid,
	        @origin_latitude::text::numeric, @origin_longitude::text::numeric, @origin_facility_code,
	        @destination_latitude::text::numeric, @destination_longitude::text::numeric, @destination_facility_code)`

func cargoInsertArgs(id string) pgx.StrictNamedArgs {
	return pgx.StrictNamedArgs{
		"id": id, "description": "Freight", "weight": "0.001",
		"vessel_id":       "019af0d0-0000-7000-8000-000000000101",
		"owner_client_id": "019af0d0-0000-7000-8000-000000000001",
		"created_by":      "019af0d0-0000-7000-8000-000000000001",
		"updated_by":      "019af0d0-0000-7000-8000-000000000001",
		"origin_latitude": "-90", "origin_longitude": "-180", "origin_facility_code": nil,
		"destination_latitude": "90", "destination_longitude": "180", "destination_facility_code": nil,
	}
}

func seedCargoMigrationFixtures(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	exec(t, pool, `INSERT INTO api_clients (id, name, role)
		VALUES ('019af0d0-0000-7000-8000-000000000001', 'cargo-operator', 'operator'),
		       ('019af0d0-0000-7000-8000-000000000002', 'cargo-fleet-admin', 'fleet_admin')`)
	exec(t, pool, `INSERT INTO facilities (code, name, kind, latitude, longitude, owner_client_id, created_at, updated_at)
		VALUES ('TEST-DOCK', 'Test dock', 'terminal', 51.9, 4.1, '019af0d0-0000-7000-8000-000000000001', now(), now())`)
	exec(t, pool, `INSERT INTO vessels (id, name, capacity_tonnes, latitude, longitude, facility_code,
		       created_at, created_by, updated_at, updated_by)
		VALUES ('019af0d0-0000-7000-8000-000000000101', 'Test vessel', 100, 51.9, 4.1, 'TEST-DOCK',
		        now(), '019af0d0-0000-7000-8000-000000000002', now(), '019af0d0-0000-7000-8000-000000000002')`)
}

func cargoPrerequisiteRows(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var got string
	err := pool.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'clients', (SELECT jsonb_agg(api_clients ORDER BY id) FROM api_clients),
		'facilities', (SELECT jsonb_agg(facilities ORDER BY code) FROM facilities),
		'vessels', (SELECT jsonb_agg(vessels ORDER BY id) FROM vessels),
		'positions', (SELECT jsonb_agg(vessel_positions ORDER BY id) FROM vessel_positions)
	)::text`).Scan(&got)
	require.NoError(t, err)
	return got
}

func assertCargoSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var enum []string
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT ARRAY(
		SELECT enumlabel::text FROM pg_enum WHERE enumtypid = to_regtype('cargo_status') ORDER BY enumsortorder
	)`).Scan(&enum))
	assert.Equal(t, []string{"pending", "in_transit", "delivered", "cancelled"}, enum)

	rows, err := pool.Query(t.Context(), `SELECT format('%s %s%s%s', a.attname, format_type(a.atttypid, a.atttypmod),
		CASE WHEN a.attnotnull THEN ' NOT NULL' ELSE '' END,
		coalesce(' DEFAULT ' || pg_get_expr(d.adbin, d.adrelid), ''))
		FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE a.attrelid = to_regclass('cargoes') AND a.attnum > 0 AND NOT a.attisdropped`)
	require.NoError(t, err)
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"id uuid NOT NULL", "description text NOT NULL", "weight_tonnes numeric(12,3) NOT NULL",
		"status cargo_status NOT NULL DEFAULT 'pending'::cargo_status", "vessel_id uuid NOT NULL",
		"origin_latitude numeric(9,6)", "origin_longitude numeric(9,6)", "origin_facility_code text",
		"destination_latitude numeric(9,6)", "destination_longitude numeric(9,6)", "destination_facility_code text",
		"owner_client_id uuid NOT NULL", "version bigint NOT NULL DEFAULT 1",
		"created_at timestamp with time zone NOT NULL", "created_by uuid NOT NULL",
		"updated_at timestamp with time zone NOT NULL", "updated_by uuid NOT NULL",
	}, columns, "cargo columns")

	rows, err = pool.Query(t.Context(), `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid = to_regclass('cargoes') AND contype IN ('p', 'f')`)
	require.NoError(t, err)
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"PRIMARY KEY (id)",
		"FOREIGN KEY (vessel_id) REFERENCES vessels(id) ON DELETE RESTRICT",
		"FOREIGN KEY (origin_facility_code) REFERENCES facilities(code) ON DELETE RESTRICT",
		"FOREIGN KEY (destination_facility_code) REFERENCES facilities(code) ON DELETE RESTRICT",
		"FOREIGN KEY (owner_client_id) REFERENCES api_clients(id) ON DELETE RESTRICT",
		"FOREIGN KEY (created_by) REFERENCES api_clients(id) ON DELETE RESTRICT",
		"FOREIGN KEY (updated_by) REFERENCES api_clients(id) ON DELETE RESTRICT",
	}, keys, "cargo primary and foreign keys")

	rows, err = pool.Query(t.Context(), `SELECT replace(indexdef, format(' ON %I.', schemaname), ' ON ')
		FROM pg_indexes WHERE schemaname = current_schema() AND tablename = 'cargoes'`)
	require.NoError(t, err)
	indexes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"CREATE UNIQUE INDEX cargoes_pkey ON cargoes USING btree (id)",
		"CREATE INDEX cargoes_created_at_id_idx ON cargoes USING btree (created_at, id)",
		"CREATE INDEX cargoes_status_created_at_id_idx ON cargoes USING btree (status, created_at, id)",
		"CREATE INDEX cargoes_vessel_id_created_at_id_idx ON cargoes USING btree (vessel_id, created_at, id)",
		"CREATE INDEX cargoes_owner_client_id_created_at_id_idx ON cargoes USING btree (owner_client_id, created_at, id)",
		"CREATE INDEX cargoes_owner_client_id_status_created_at_id_idx ON cargoes USING btree (owner_client_id, status, created_at, id)",
		"CREATE INDEX cargoes_active_vessel_weight_idx ON cargoes USING btree (vessel_id) INCLUDE (weight_tonnes)" +
			" WHERE (status = ANY (ARRAY['pending'::cargo_status, 'in_transit'::cargo_status]))",
	}, indexes, "cargo indexes")
}

func openEmbeddedMigrator(t *testing.T, databaseURL string) *migrate.Migrate {
	t.Helper()
	source, err := iofs.New(database.Migrations, ".")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", source, "pgx5"+strings.TrimPrefix(databaseURL, "postgres"))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	return m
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
