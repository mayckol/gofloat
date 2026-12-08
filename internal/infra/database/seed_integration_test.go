//go:build integration

package database_test

import (
	"net/http/httptest"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/testdb"
)

// demoClientRoles is the client and role each demo key of .env.example belongs to, per docs/roles.md.
var demoClientRoles = map[string]struct {
	client string
	role   entity.Role
}{
	"DEMO_VIEWER_API_KEY":      {"demo-viewer", entity.RoleViewer},
	"DEMO_TRACKER_API_KEY":     {"demo-tracker", entity.RoleTracker},
	"DEMO_OPERATOR_API_KEY":    {"demo-operator", entity.RoleOperator},
	"DEMO_FLEET_ADMIN_API_KEY": {"demo-fleet-admin", entity.RoleFleetAdmin},
	"DEMO_ADMIN_API_KEY":       {"demo-admin", entity.RoleAdmin},
}

var demoKeyIDs = []string{"DemoViewer01", "DemoTracker1", "DemoOperator", "DemoFleetAdm", "DemoAdmin001"}

const demoOperatorID = "019af0d0-0000-7000-8000-000000000003"

func demoRoles(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT name, role::text FROM api_clients WHERE name LIKE 'demo-%'")
	require.NoError(t, err)
	roles := map[string]string{}
	var name, role string
	_, err = pgx.ForEachRow(rows, []any{&name, &role}, func() error {
		roles[name] = role
		return nil
	})
	require.NoError(t, err)
	return roles
}

func demoKeys(t *testing.T, repo *database.APIAccessRepository) map[string]database.APIKey {
	t.Helper()
	keys := map[string]database.APIKey{}
	for _, keyID := range demoKeyIDs {
		key, err := repo.KeyByID(t.Context(), keyID)
		require.NoError(t, err, "demo key %s", keyID)
		keys[keyID] = key
	}
	return keys
}

func TestDemoSeedPreservesEditedWarehouseAndRevokedKeys(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := database.NewAPIAccessRepository(pool)
	_, err := pool.Exec(t.Context(), `
		INSERT INTO api_clients (id, name, role)
		VALUES ('019af0d0-0000-7000-8000-000000000022', 'another-operator', 'operator')
	`)
	require.NoError(t, err)
	wantRoles := map[string]string{}
	for _, demo := range demoClientRoles {
		wantRoles[demo.client] = string(demo.role)
	}

	require.NoError(t, testdb.ApplyDemoSeed(t, pool))

	require.Equal(t, wantRoles, demoRoles(t, pool), "demo clients after the first seed")
	var code, name, owner, creator, updater string
	var latitude, longitude float64
	var version int
	var active bool
	err = pool.QueryRow(t.Context(), `
		SELECT code, name, owner_client_id::text, created_by::text, updated_by::text,
			latitude, longitude, version, deactivated_at IS NULL AND deactivated_by IS NULL
		FROM logistics_sites WHERE kind = 'warehouse'
	`).Scan(&code, &name, &owner, &creator, &updater, &latitude, &longitude, &version, &active)
	require.NoError(t, err)
	assert.Equal(t, "DEMO-WH01", code)
	assert.Equal(t, "Demo Warehouse", name)
	assert.Equal(t, demoOperatorID, owner)
	assert.Equal(t, owner, creator)
	assert.Equal(t, owner, updater)
	assert.Equal(t, -23.930, latitude)
	assert.Equal(t, -46.340, longitude)
	assert.Equal(t, 1, version)
	assert.True(t, active)

	first := demoKeys(t, repo)
	for keyID, key := range first {
		assert.Equal(t, "test", key.Env, "env of %s", keyID)
		assert.Equal(t, key.CreatedAt.Add(90*24*time.Hour), key.ExpiresAt, "expires_at of %s", keyID)
		assert.True(t, key.ExpiresAt.After(time.Now()), "%s is already expired", keyID)
	}
	revoked, _, err := repo.RevokeKey(t.Context(), "DemoViewer01", "alice")
	require.NoError(t, err)
	first["DemoViewer01"] = revoked

	exec(t, pool, `
		UPDATE logistics_sites SET name = 'Renamed Demo Warehouse', latitude = -23.934, longitude = -46.345, version = 3,
			updated_at = now() + interval '1 day', deactivated_at = now() + interval '2 days',
			updated_by = (SELECT id FROM api_clients WHERE name = 'demo-fleet-admin'),
			deactivated_by = (SELECT id FROM api_clients WHERE name = 'demo-admin')
		WHERE code = 'DEMO-WH01'
	`)
	const warehouses = "SELECT to_jsonb(p)::text FROM logistics_sites p WHERE kind = 'warehouse' ORDER BY code"
	edited := jsonRows(t, pool, warehouses)
	require.Len(t, edited, 1, "warehouses before reseed")

	require.NoError(t, testdb.ApplyDemoSeed(t, pool))

	assert.Equal(t, edited, jsonRows(t, pool, warehouses), "complete warehouse state after reseed")
	assert.Equal(t, wantRoles, demoRoles(t, pool), "demo clients after the second seed")
	assert.Equal(t, first, demoKeys(t, repo), "the second seed changed a demo key")
}

func TestDemoSeedRejectsConflictingWarehouseOwner(t *testing.T) {
	for _, tt := range []struct {
		name, clientID, clientName, role string
		hasWarehouse                     bool
	}{
		{"reserved ID only", demoOperatorID, "another-operator", "operator", false},
		{"reserved ID owns existing warehouse", demoOperatorID, "another-operator", "operator", true},
		{"reserved name only", "019af0d0-0000-7000-8000-000000000022", "demo-operator", "operator", false},
		{"reserved ID and name with wrong role", demoOperatorID, "demo-operator", "viewer", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, _ := testdb.New(t)
			_, err := pool.Exec(t.Context(), "INSERT INTO api_clients (id, name, role) VALUES ($1, $2, $3)",
				tt.clientID, tt.clientName, tt.role)
			require.NoError(t, err)
			if tt.hasWarehouse {
				_, err := pool.Exec(t.Context(), `
					INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
					VALUES ('DEMO-WH01', 'Existing Warehouse', 'warehouse', 10, 20, $1, $1, $1)`, tt.clientID)
				require.NoError(t, err)
			}
			const warehouses = "SELECT to_jsonb(p)::text FROM logistics_sites p WHERE kind = 'warehouse' ORDER BY code"
			beforeWarehouses := jsonRows(t, pool, warehouses)
			repo := database.NewAPIAccessRepository(pool)
			before, err := repo.ClientByName(t.Context(), tt.clientName)
			require.NoError(t, err)

			err = testdb.ApplyDemoSeed(t, pool)
			require.ErrorContains(t, err, "002_demo_logistics_sites.sql: ERROR: cannot seed warehouse DEMO-WH01: expected demo-operator client")

			after, err := repo.ClientByName(t.Context(), tt.clientName)
			require.NoError(t, err)
			assert.Equal(t, before, after, "seed changed the conflicting client")
			assert.Equal(t, beforeWarehouses, jsonRows(t, pool, warehouses), "seed changed the warehouses")
			assert.Empty(t, jsonRows(t, pool, "SELECT key_id FROM api_keys WHERE key_id = 'DemoOperator'"))
		})
	}
}

func TestDemoSeedRejectsWarehouseCodeOwnedByAnotherOperator(t *testing.T) {
	pool, _ := testdb.New(t)
	exec(t, pool, `INSERT INTO api_clients (id, name, role)
		VALUES ('019af0d0-0000-7000-8000-000000000022', 'another-operator', 'operator')`)
	exec(t, pool, `
		INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
		SELECT 'DEMO-WH01', 'Existing Warehouse', 'warehouse', 10, 20, id, id, id
		FROM api_clients WHERE name = 'another-operator'
	`)
	const warehouse = "SELECT to_jsonb(p)::text FROM logistics_sites p WHERE code = 'DEMO-WH01'"
	before := jsonRows(t, pool, warehouse)
	require.Len(t, before, 1)

	err := testdb.ApplyDemoSeed(t, pool)
	require.ErrorContains(t, err, "cannot seed warehouse DEMO-WH01: code collides")
	assert.Equal(t, before, jsonRows(t, pool, warehouse))
}

// envExampleKeyLine matches a commented demo key line of .env.example: # DEMO_<ROLE>_API_KEY=<key>.
var envExampleKeyLine = regexp.MustCompile(`(?m)^# (DEMO_[A-Z_]+_API_KEY)=(\S+)$`)

func TestEveryDemoKeyInEnvExampleAuthenticatesAsItsClientAndRole(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := database.NewAPIAccessRepository(pool)
	require.NoError(t, testdb.ApplyDemoSeed(t, pool))
	snapshot := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
		Interval: 100 * time.Millisecond, MaxAge: time.Minute, Logger: zap.NewNop(),
	})
	startKeySnapshot(t, snapshot)
	authenticator := middleware.NewAPIKeyAuthenticator(snapshot, time.Now)
	example, err := os.ReadFile("../../../.env.example")
	require.NoError(t, err)

	documented := map[string]bool{}
	for _, match := range envExampleKeyLine.FindAllStringSubmatch(string(example), -1) {
		name, key := match[1], match[2]
		want, isDemoKey := demoClientRoles[name]
		require.True(t, isDemoKey, ".env.example documents %s, which is not a demo key", name)
		documented[name] = true
		r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/vessels", nil)
		r.Header.Set("X-API-Key", key)

		principal, err := authenticator.Authenticate(httptest.NewRecorder(), r)

		require.NoError(t, err, "%s does not authenticate", name)
		assert.Equal(t, want.client, principal.Name, "client of %s", name)
		assert.Equal(t, want.role, principal.Role, "role of %s", name)
	}
	assert.Len(t, documented, len(demoClientRoles), ".env.example documents %v of the demo keys", documented)
}
