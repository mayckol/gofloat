//go:build integration

package database_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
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

// applyDemoSeed runs the seed files as the compose seed service does: every file, whole, in name order.
func applyDemoSeed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	files, err := filepath.Glob("seed/*.sql")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	slices.Sort(files)
	for _, file := range files {
		sql, err := os.ReadFile(file)
		require.NoError(t, err)
		_, err = pool.Exec(t.Context(), string(sql))
		require.NoError(t, err, "applying %s", file)
	}
}

func clientRoles(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "SELECT name, role::text FROM api_clients")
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

func demoKeys(t *testing.T, repo *repository.APIAccessRepository) map[string]database.APIKey {
	t.Helper()
	keys := map[string]database.APIKey{}
	for _, keyID := range demoKeyIDs {
		key, err := repo.KeyByID(t.Context(), keyID)
		require.NoError(t, err, "demo key %s", keyID)
		keys[keyID] = key
	}
	return keys
}

func TestDemoSeedCreatesOneClientPerRoleAndChangesNothingWhenRunAgain(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	wantRoles := map[string]string{}
	for _, demo := range demoClientRoles {
		wantRoles[demo.client] = string(demo.role)
	}

	applyDemoSeed(t, pool)

	require.Equal(t, wantRoles, clientRoles(t, pool), "demo clients after the first seed")
	first := demoKeys(t, repo)
	for keyID, key := range first {
		assert.Equal(t, "test", key.Env, "env of %s", keyID)
		assert.Equal(t, key.CreatedAt.Add(90*24*time.Hour), key.ExpiresAt, "expires_at of %s", keyID)
		assert.True(t, key.ExpiresAt.After(time.Now()), "%s is already expired", keyID)
	}
	revoked, _, err := repo.RevokeKey(t.Context(), "DemoViewer01", "alice")
	require.NoError(t, err)
	first["DemoViewer01"] = revoked

	applyDemoSeed(t, pool)

	assert.Equal(t, wantRoles, clientRoles(t, pool), "demo clients after the second seed")
	assert.Equal(t, first, demoKeys(t, repo), "the second seed changed a demo key")
}

func TestDemoSeedAddsAPrivateWarehouseOfTheDemoOperatorAndKeepsItsEdits(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewFacilityRepository(pool)

	applyDemoSeed(t, pool)

	warehouse, err := repo.Get(t.Context(), "DEMO-WH01")
	require.NoError(t, err)
	assert.Equal(t, entity.FacilityKind("warehouse"), warehouse.Kind)
	require.NotNil(t, warehouse.OwnerClientID)
	assert.Equal(t, "019af0d0-0000-7000-8000-000000000003", warehouse.OwnerClientID.String(), "owned by demo-operator")
	warehouse.Name = "Renamed Demo Warehouse"
	_, err = repo.Update(t.Context(), warehouse)
	require.NoError(t, err)

	applyDemoSeed(t, pool)

	again, err := repo.Get(t.Context(), "DEMO-WH01")
	require.NoError(t, err)
	assert.Equal(t, "Renamed Demo Warehouse", again.Name, "the second seed kept the edit")
}

func TestDemoSeedAddsVesselsWithTheirFirstPositionAndKeepsTheirMoves(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewVesselRepository(pool)
	aurora := uuid.MustParse("019af0d0-0000-7000-8000-000000000101")

	applyDemoSeed(t, pool)

	vessel, err := repo.Get(t.Context(), aurora)
	require.NoError(t, err)
	require.NotNil(t, vessel.Location)
	assert.Equal(t, "DEMO-WH01", *vessel.Location.FacilityCode)
	var vessels, positions int
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM vessels`).Scan(&vessels))
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM vessel_positions`).Scan(&positions))
	assert.Equal(t, 3, vessels)
	assert.Equal(t, 3, positions, "one first position per vessel")
	vessel.Name = "Renamed Aurora"
	require.NoError(t, repo.Update(t.Context(), vessel))

	applyDemoSeed(t, pool)

	again, err := repo.Get(t.Context(), aurora)
	require.NoError(t, err)
	assert.Equal(t, "Renamed Aurora", again.Name, "the second seed kept the edit")
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM vessel_positions`).Scan(&positions))
	assert.Equal(t, 3, positions, "the second seed added no position")
}

// envExampleKeyLine matches a commented demo key line of .env.example: # DEMO_<ROLE>_API_KEY=<key>.
var envExampleKeyLine = regexp.MustCompile(`(?m)^# (DEMO_[A-Z_]+_API_KEY)=(\S+)$`)

func TestEveryDemoKeyInEnvExampleAuthenticatesAsItsClientAndRole(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	applyDemoSeed(t, pool)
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
