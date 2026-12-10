//go:build integration

package database_test

import (
	"cmp"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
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
	"github.com/mayckol/gofloat/internal/infra/messaging"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/pkg/apperr"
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
	assert.Equal(t, 3+8, positions, "one first position per vessel and the eight moves of the demo voyages (004)")
	vessel.Name = "Renamed Aurora"
	require.NoError(t, repo.Update(t.Context(), vessel))

	applyDemoSeed(t, pool)

	again, err := repo.Get(t.Context(), aurora)
	require.NoError(t, err)
	assert.Equal(t, "Renamed Aurora", again.Name, "the second seed kept the edit")
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM vessel_positions`).Scan(&positions))
	assert.Equal(t, 3+8, positions, "the second seed added no position")
}

// seededRows counts the rows of the tables the demo cargoes write.
func seededRows(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, table := range []string{"cargoes", "tracking_entries", "vessel_positions", "outbox", "cargo_events"} {
		var n int
		require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n))
		counts[table] = n
	}
	return counts
}

// describeHistory writes each history item as one line: source, status, where, and the marks of the
// internal view. An id is shortened to its last three digits.
func describeHistory(items []entity.HistoryItem) []string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		parts := []string{string(item.Source)}
		if item.StatusAtTime != "" {
			parts = append(parts, string(item.StatusAtTime))
		}
		if l := item.Location; l != nil {
			parts = append(parts, cmp.Or(valueOrEmpty(l.FacilityCode), "at sea"))
			if l.Latitude != nil {
				parts = append(parts, fmt.Sprintf("(%.3f, %.3f)", *l.Latitude, *l.Longitude))
			}
		}
		if item.Visibility == entity.VisibilityInternal {
			parts = append(parts, "internal")
		}
		if item.CorrectsID != nil {
			parts = append(parts, "corrects "+item.CorrectsID.String()[33:])
		}
		if item.CorrectedBy != nil {
			parts = append(parts, "corrected by "+item.CorrectedBy.String()[33:])
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return lines
}

func valueOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestDemoSeedBooksCargoInEveryStatusWithItsHistoryAndEventsOnce(t *testing.T) {
	pool, _ := testdb.New(t)
	var (
		viewer   = entity.Principal{ID: uuid.MustParse("019af0d0-0000-7000-8000-000000000001"), Role: entity.RoleViewer}
		tracker  = entity.Principal{ID: uuid.MustParse("019af0d0-0000-7000-8000-000000000002"), Role: entity.RoleTracker}
		operator = entity.Principal{ID: uuid.MustParse("019af0d0-0000-7000-8000-000000000003"), Role: entity.RoleOperator}
		cargo    = func(n string) uuid.UUID { return uuid.MustParse("019af0d0-0000-7000-8000-000000000" + n) }
	)
	cargoes := repository.NewCargoRepository(pool)
	tracking := service.NewTracking(cargoes, repository.NewTrackingRepository(pool), nil, nil, nil, time.Now)

	applyDemoSeed(t, pool)
	first := seededRows(t, pool)
	applyDemoSeed(t, pool)

	assert.Equal(t, map[string]int{
		"cargoes": 4, "tracking_entries": 11, "vessel_positions": 3 + 8, "outbox": 4, "cargo_events": 0,
	}, first, "rows after the first seed")
	assert.Equal(t, first, seededRows(t, pool), "the second seed inserted nothing")

	t.Run("the operator owns one cargo per status and the viewer none", func(t *testing.T) {
		owned, err := cargoes.List(t.Context(), &operator.ID, database.CargoQuery{Limit: 10})
		require.NoError(t, err)
		statuses := map[uuid.UUID]entity.CargoStatus{}
		for _, c := range owned {
			statuses[c.ID] = c.Status
			assert.Equal(t, operator.ID, c.CreatedBy, "booked by the operator")
			assert.False(t, c.UpdatedAt.After(time.Now()), "%s changed in the future", c.ID)
		}
		assert.Equal(t, map[uuid.UUID]entity.CargoStatus{
			cargo("301"): entity.CargoStatusDelivered, cargo("302"): entity.CargoStatusInTransit,
			cargo("303"): entity.CargoStatusCancelled, cargo("304"): entity.CargoStatusPending,
		}, statuses)
		none, err := cargoes.List(t.Context(), &viewer.ID, database.CargoQuery{Limit: 10})
		require.NoError(t, err)
		assert.Empty(t, none)
		_, err = tracking.History(t.Context(), viewer, cargo("302"), service.HistoryListQuery{Limit: 50})
		var problem *apperr.Error
		require.ErrorAs(t, err, &problem)
		assert.Equal(t, "cargo.not_found", problem.Code, "the operator's cargo is not found for the viewer")
	})

	tests := []struct {
		name  string
		who   entity.Principal
		cargo uuid.UUID
		want  []string
	}{
		{"delivered, customer view", operator, cargo("301"), []string{
			"created pending NLRTM",
			"status_change in_transit NLRTM",
			"departure NLRTM",
			"arrival DEHAM",
			"status_change delivered DEHAM",
		}},
		{"delivered, internal view", tracker, cargo("301"), []string{
			"created pending NLRTM (51.948, 4.142)",
			"status_change in_transit NLRTM (51.948, 4.142)",
			"vessel_position at sea (53.400, 6.200)",
			"vessel_position DEHAM (53.546, 9.966)",
			"status_change delivered DEHAM (53.546, 9.966)",
		}},
		{"in transit, customer view", operator, cargo("302"), []string{
			"created pending USNYC",
			"status_change in_transit USNYC",
			"departure USNYC",
			"correction in_transit at sea",
		}},
		{"in transit, internal view", tracker, cargo("302"), []string{
			"created pending USNYC (40.684, -74.044)",
			"status_change in_transit USNYC (40.684, -74.044)",
			"vessel_position at sea (41.000, -60.000)",
			"manual in_transit at sea (41.800, -5.200) corrected by 408",
			"correction in_transit at sea (41.800, -52.000) corrects 406",
			"vessel_position at sea (44.500, -40.000)",
			"manual in_transit at sea (45.900, -33.000) internal",
			"vessel_position at sea (47.000, -25.000)",
		}},
		{"cancelled, customer view", operator, cargo("303"), []string{
			"created pending DEMO-WH01",
			"status_change cancelled DEMO-WH01",
		}},
		{"pending, customer view", operator, cargo("304"), []string{
			"created pending DEMO-WH01",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := tracking.History(t.Context(), tt.who, tt.cargo, service.HistoryListQuery{Limit: 50})

			require.NoError(t, err)
			assert.Equal(t, tt.want, describeHistory(page.Items))
		})
	}

	t.Run("each vessel is at its latest position, Demo Aurora still at DEMO-WH01", func(t *testing.T) {
		vessels := repository.NewVesselRepository(pool)
		for id, want := range map[string]struct {
			facility string
			version  int64
		}{"101": {"DEMO-WH01", 1}, "102": {"NLRTM", 5}, "103": {"", 5}} {
			vessel, err := vessels.Get(t.Context(), uuid.MustParse("019af0d0-0000-7000-8000-000000000"+id))
			require.NoError(t, err)
			latest, err := vessels.LatestPosition(t.Context(), vessel.ID)
			require.NoError(t, err)
			require.NotNil(t, vessel.Location)
			assert.True(t, vessel.Location.SameAs(latest.Location), "%s is at its latest position", vessel.Name)
			assert.Equal(t, want.facility, valueOrEmpty(vessel.Location.FacilityCode), vessel.Name)
			assert.Equal(t, want.version, vessel.Version, "one version per move of %s", vessel.Name)
		}
	})

	t.Run("each status change waits in the outbox as the service writes it", func(t *testing.T) {
		messages, err := repository.NewOutboxRepository(pool).Unpublished(t.Context(), 10)
		require.NoError(t, err)
		type change struct {
			cargo    uuid.UUID
			from, to entity.CargoStatus
		}
		var changes []change
		for _, m := range messages {
			assert.Equal(t, messaging.TopicStatusChanged, m.Type)
			assert.Empty(t, m.TraceContext)
			event, err := messaging.DecodeStatusEvent(m.Payload)
			require.NoError(t, err)
			assert.Equal(t, m.EventID, event.EventID)
			assert.Equal(t, m.CargoID, event.CargoID)
			var entryAt time.Time
			require.NoError(t, pool.QueryRow(t.Context(), `SELECT recorded_at FROM tracking_entries
				WHERE cargo_id = $1 AND source = 'status_change' AND status_at_time = $2`, event.CargoID, event.NewStatus).Scan(&entryAt))
			assert.True(t, entryAt.Equal(event.OccurredAt), "the event of %s at its status change entry", event.NewStatus)
			changes = append(changes, change{event.CargoID, event.OldStatus, event.NewStatus})
		}
		assert.Equal(t, []change{
			{cargo("301"), entity.CargoStatusPending, entity.CargoStatusInTransit},
			{cargo("301"), entity.CargoStatusInTransit, entity.CargoStatusDelivered},
			{cargo("302"), entity.CargoStatusPending, entity.CargoStatusInTransit},
			{cargo("303"), entity.CargoStatusPending, entity.CargoStatusCancelled},
		}, changes, "in the order they happened")
	})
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
