//go:build integration

package webserver_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/routes"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
)

// vesselEnv is facilityEnv with the vessel routes mounted too, the pool to count position rows, and a
// private warehouse of client A, ACME-WH01, to put vessels in.
type vesselEnv struct {
	facilityEnv
	pool *pgxpool.Pool
}

func newVesselEnv(t *testing.T) vesselEnv {
	t.Helper()
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	clientA := dbAuthClient(t, repo, "acme", entity.RoleViewer)
	clientB := dbAuthClient(t, repo, "globex", entity.RoleViewer)
	tracker := dbAuthClient(t, repo, "platform-tracker", entity.RoleTracker)
	fleetAdmin := dbAuthClient(t, repo, "platform-fleet", entity.RoleFleetAdmin)
	env := vesselEnv{facilityEnv: facilityEnv{clientA: clientA.ID}, pool: pool}
	env.viewerA, _ = dbAuthKey(t, repo, clientA.ID)
	env.viewerB, _ = dbAuthKey(t, repo, clientB.ID)
	env.tracker, _ = dbAuthKey(t, repo, tracker.ID)
	env.fleetAdmin, _ = dbAuthKey(t, repo, fleetAdmin.ID)
	snapshot := dbAuthSnapshot(t, repo, time.Minute, 2*time.Minute)

	tx := database.NewTxManager(pool)
	facilityService := service.NewFacilities(repository.NewFacilityRepository(pool), tx, time.Now)
	facilities := handlers.NewFacilities(facilityService)
	vessels := handlers.NewVessels(service.NewVessels(repository.NewVesselRepository(pool), facilityService, tx, time.Now))
	env.srv = webserver.New(dbAuthOptions(snapshot, time.Now, routes.Mount(routes.Handlers{Facilities: facilities, Vessels: vessels})))
	env.createWarehouseOfA(t)
	return env
}

// createVessel registers a vessel as the fleet admin and returns its body.
func (env vesselEnv) createVessel(t *testing.T, body string) map[string]any {
	t.Helper()
	rec := env.do(http.MethodPost, "/api/v1/vessels", env.fleetAdmin, body)
	require.Equal(t, http.StatusCreated, rec.Code, "create: %s", rec.Body)
	return decodeBody(t, rec)
}

func (env vesselEnv) positions(t *testing.T, vesselID any) int {
	t.Helper()
	var count int
	err := env.pool.QueryRow(t.Context(), `SELECT count(*) FROM vessel_positions WHERE vessel_id = $1`, vesselID).Scan(&count)
	require.NoError(t, err)
	return count
}

func (env vesselEnv) latestPositionID(t *testing.T, vesselID any) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := env.pool.QueryRow(t.Context(),
		`SELECT id FROM vessel_positions WHERE vessel_id = $1 ORDER BY recorded_at DESC, id DESC LIMIT 1`, vesselID).Scan(&id)
	require.NoError(t, err)
	return id
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return body
}

func vesselPath(body map[string]any, suffix ...string) string {
	path := fmt.Sprint("/api/v1/vessels/", body["id"])
	for _, s := range suffix {
		path += s
	}
	return path
}

func TestCreateVesselAtAFacilityTakesItsCoordinates(t *testing.T) {
	env := newVesselEnv(t)

	rec := env.do(http.MethodPost, "/api/v1/vessels", env.fleetAdmin,
		`{"name":"  Aurora ","capacity_tonnes":1500.5,"location":{"facility_code":"ACME-WH01"}}`)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	body := decodeBody(t, rec)
	assert.Equal(t, vesselPath(body), rec.Header().Get("Location"))
	assert.Equal(t, `"1"`, rec.Header().Get("ETag"))
	assert.Equal(t, "Aurora", body["name"], "the name is stored trimmed")
	assert.Equal(t, map[string]any{"latitude": 51.9, "longitude": 4.1, "facility_code": "ACME-WH01"}, body["location"])
	assert.Equal(t, 1, env.positions(t, body["id"]), "create logs the first position")
}

func TestCreateVesselWithoutALocationLogsNoPosition(t *testing.T) {
	env := newVesselEnv(t)

	body := env.createVessel(t, `{"name":"Borealis","capacity_tonnes":10}`)

	assert.Nil(t, body["location"])
	assert.Equal(t, 0, env.positions(t, body["id"]))
}

func TestCreateVesselRefusals(t *testing.T) {
	env := newVesselEnv(t)
	env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10}`)
	tests := []struct {
		name       string
		key        string
		body       string
		wantStatus int
		wantCode   string
		wantFields []string
	}{
		{"a viewer may not create", env.viewerA, `{"name":"Cygnus","capacity_tonnes":10}`,
			http.StatusForbidden, "auth.forbidden", nil},
		{"a name in service, in another case", env.fleetAdmin, `{"name":"AURORA","capacity_tonnes":10}`,
			http.StatusConflict, "vessel.name_taken", nil},
		{"an unknown facility", env.fleetAdmin, `{"name":"Cygnus","capacity_tonnes":10,"location":{"facility_code":"XXXXX"}}`,
			http.StatusUnprocessableEntity, "location.facility_not_found", nil},
		{"invalid fields", env.fleetAdmin, `{"name":"","capacity_tonnes":0,"location":{"latitude":1.1234567}}`,
			http.StatusUnprocessableEntity, "validation.failed", []string{"capacity_tonnes", "location", "location.latitude", "name"}},
		{"an unknown field", env.fleetAdmin, `{"name":"Cygnus","capacity_tonnes":10,"flag":"PA"}`,
			http.StatusBadRequest, "request.malformed", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodPost, "/api/v1/vessels", tt.key, tt.body)

			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			problem := decodeProblem(t, rec)
			assert.Equal(t, tt.wantCode, problem["code"])
			if tt.wantFields != nil {
				assert.Equal(t, tt.wantFields, problemFields(t, problem))
			}
		})
	}
}

func TestVesselReadsShowEachCallerItsOwnView(t *testing.T) {
	env := newVesselEnv(t)
	atWarehouse := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10,"location":{"facility_code":"ACME-WH01"}}`)
	atSea := env.createVessel(t, `{"name":"Borealis","capacity_tonnes":10,"location":{"latitude":-10.5,"longitude":20.25}}`)
	tests := []struct {
		name         string
		key          string
		vessel       map[string]any
		wantLocation map[string]any
	}{
		{"the owner of the private warehouse sees its code", env.viewerA, atWarehouse,
			map[string]any{"facility_code": "ACME-WH01"}},
		{"another customer sees no facility it may not see", env.viewerB, atWarehouse,
			map[string]any{"facility_code": nil}},
		{"a customer sees a vessel at sea with no coordinates", env.viewerB, atSea,
			map[string]any{"facility_code": nil}},
		{"internal:read sees the coordinates too", env.tracker, atWarehouse,
			map[string]any{"latitude": 51.9, "longitude": 4.1, "facility_code": "ACME-WH01"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodGet, vesselPath(tt.vessel), tt.key, "")

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, `"1"`, rec.Header().Get("ETag"))
			body := decodeBody(t, rec)
			assert.Equal(t, tt.wantLocation, body["location"])
			assert.NotEmpty(t, body["created_by"], "who made a change is in every view (Q27)")

			list := decodeBody(t, env.do(http.MethodGet, "/api/v1/vessels", tt.key, ""))
			for _, item := range list["data"].([]any) {
				if item.(map[string]any)["id"] == tt.vessel["id"] {
					assert.Equal(t, tt.wantLocation, item.(map[string]any)["location"], "the list shows the same view")
				}
			}
		})
	}
}

func TestGetVesselRefusals(t *testing.T) {
	env := newVesselEnv(t)

	unknown := env.do(http.MethodGet, "/api/v1/vessels/"+uuid.Must(uuid.NewV7()).String(), env.viewerA, "")
	notAnID := env.do(http.MethodGet, "/api/v1/vessels/not-an-id", env.viewerA, "")

	require.Equal(t, http.StatusNotFound, unknown.Code, unknown.Body.String())
	assert.Equal(t, "vessel.not_found", decodeProblem(t, unknown)["code"])
	require.Equal(t, http.StatusUnprocessableEntity, notAnID.Code, notAnID.Body.String())
	assert.Equal(t, []string{"id"}, problemFields(t, decodeProblem(t, notAnID)))
}

func TestListVesselsPagesNewestFirst(t *testing.T) {
	env := newVesselEnv(t)
	for _, name := range []string{"V1", "V2", "V3"} {
		env.createVessel(t, `{"name":"`+name+`","capacity_tonnes":1}`)
	}

	first := decodeBody(t, env.do(http.MethodGet, "/api/v1/vessels?limit=2", env.viewerA, ""))
	require.NotNil(t, first["next_cursor"])
	second := decodeBody(t, env.do(http.MethodGet, "/api/v1/vessels?limit=2&cursor="+first["next_cursor"].(string), env.viewerA, ""))

	assert.Equal(t, []string{"V3", "V2"}, names(first))
	assert.Equal(t, []string{"V1"}, names(second))
	assert.Nil(t, second["next_cursor"])
}

func names(page map[string]any) []string {
	var out []string
	for _, item := range page["data"].([]any) {
		out = append(out, item.(map[string]any)["name"].(string))
	}
	return out
}

func TestEditVesselNeedsTheCurrentVersion(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10}`)

	missing := env.do(http.MethodPatch, vesselPath(vessel), env.fleetAdmin, `{"capacity_tonnes":20}`)
	edited := env.do(http.MethodPatch, vesselPath(vessel), env.fleetAdmin, `{"name":"Aurora II","capacity_tonnes":20}`, `"1"`)
	stale := env.do(http.MethodPatch, vesselPath(vessel), env.fleetAdmin, `{"capacity_tonnes":30}`, `"1"`)

	require.Equal(t, http.StatusPreconditionRequired, missing.Code, missing.Body.String())
	assert.Equal(t, "precondition.required", decodeProblem(t, missing)["code"])
	require.Equal(t, http.StatusOK, edited.Code, edited.Body.String())
	assert.Equal(t, `"2"`, edited.Header().Get("ETag"))
	assert.Equal(t, "Aurora II", decodeBody(t, edited)["name"])
	assert.InDelta(t, 20.0, decodeBody(t, edited)["capacity_tonnes"], 1e-9)
	require.Equal(t, http.StatusPreconditionFailed, stale.Code, stale.Body.String())
	assert.Equal(t, "precondition.failed", decodeProblem(t, stale)["code"])
}

func TestMoveVesselLogsEachChangeAndIgnoresARepeat(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10,"location":{"facility_code":"NLRTM"}}`)

	moved := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"latitude":10,"longitude":20}}`)
	repeated := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"latitude":10,"longitude":20}}`, `"1"`)
	movedAgain := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"facility_code":"SGSIN"}}`, `"2"`)
	stale := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"latitude":1,"longitude":1}}`, `"2"`)

	require.Equal(t, http.StatusOK, moved.Code, moved.Body.String())
	assert.Equal(t, `"2"`, moved.Header().Get("ETag"))
	require.Equal(t, http.StatusOK, repeated.Code, "a re-sent PUT of the same location: %s", repeated.Body)
	assert.Equal(t, `"2"`, repeated.Header().Get("ETag"), "a repeat changes nothing, whatever its If-Match")
	require.Equal(t, http.StatusOK, movedAgain.Code, movedAgain.Body.String())
	assert.Equal(t, "SGSIN", decodeBody(t, movedAgain)["location"].(map[string]any)["facility_code"])
	require.Equal(t, http.StatusPreconditionFailed, stale.Code, stale.Body.String())
	assert.Equal(t, 3, env.positions(t, vessel["id"]), "create + 2 moves")
}

func TestMoveVesselRefusals(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10}`)

	viewer := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.viewerA, `{"location":{"latitude":1,"longitude":1}}`)
	unknown := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"facility_code":"XXXXX"}}`)

	require.Equal(t, http.StatusForbidden, viewer.Code, viewer.Body.String())
	require.Equal(t, http.StatusUnprocessableEntity, unknown.Code, unknown.Body.String())
	assert.Equal(t, "location.facility_not_found", decodeProblem(t, unknown)["code"])
}

func TestDeleteVesselHidesItKeepsItReadableAndFreesItsName(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10,"location":{"facility_code":"NLRTM"}}`)

	missing := env.do(http.MethodDelete, vesselPath(vessel), env.fleetAdmin, "")
	stale := env.do(http.MethodDelete, vesselPath(vessel), env.fleetAdmin, "", `"7"`)
	deleted := env.do(http.MethodDelete, vesselPath(vessel), env.fleetAdmin, "", `"1"`)
	replayed := env.do(http.MethodDelete, vesselPath(vessel), env.fleetAdmin, "", `"1"`)
	again := env.do(http.MethodDelete, vesselPath(vessel), env.fleetAdmin, "", `"2"`)

	require.Equal(t, http.StatusPreconditionRequired, missing.Code, missing.Body.String())
	require.Equal(t, http.StatusPreconditionFailed, stale.Code, stale.Body.String())
	require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
	assert.Equal(t, http.StatusNoContent, replayed.Code, "the same DELETE re-sent: %s", replayed.Body)
	assert.Equal(t, http.StatusNotFound, again.Code, "any other DELETE of a deleted vessel: %s", again.Body)

	read := decodeBody(t, env.do(http.MethodGet, vesselPath(vessel), env.fleetAdmin, ""))
	assert.NotNil(t, read["deleted_at"])
	assert.NotEmpty(t, read["deleted_by"])
	assert.NotContains(t, names(decodeBody(t, env.do(http.MethodGet, "/api/v1/vessels", env.fleetAdmin, ""))), "Aurora")
	assert.Contains(t, names(decodeBody(t, env.do(http.MethodGet, "/api/v1/vessels?include_deleted=true", env.fleetAdmin, ""))), "Aurora")

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"a new position": env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"latitude":1,"longitude":1}}`),
		"an edit":        env.do(http.MethodPatch, vesselPath(vessel), env.fleetAdmin, `{"capacity_tonnes":5}`, `"2"`),
	} {
		require.Equal(t, http.StatusConflict, rec.Code, "%s: %s", name, rec.Body)
		assert.Equal(t, "vessel.deleted", decodeProblem(t, rec)["code"], name)
	}
	env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10}`)
}

func TestCorrectingTheLatestPositionMovesTheVessel(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10,"location":{"facility_code":"NLRTM"}}`)
	wrong := env.latestPositionID(t, vessel["id"])
	path := vesselPath(vessel, "/positions/", wrong.String(), "/correction")

	rec := env.do(http.MethodPost, path, env.tracker, `{"location":{"facility_code":"BEANR"},"note":"reported the wrong port"}`)
	twice := env.do(http.MethodPost, path, env.tracker, `{"location":{"facility_code":"DEHAM"},"note":"again"}`)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	correction := decodeBody(t, rec)
	assert.Equal(t, wrong.String(), correction["corrects_id"])
	assert.Equal(t, "reported the wrong port", correction["note"])
	moved := decodeBody(t, env.do(http.MethodGet, vesselPath(vessel), env.fleetAdmin, ""))
	assert.Equal(t, "BEANR", moved["location"].(map[string]any)["facility_code"])
	assert.InDelta(t, 2.0, moved["version"], 0)
	require.Equal(t, http.StatusConflict, twice.Code, twice.Body.String())
	assert.Equal(t, "position.already_corrected", decodeProblem(t, twice)["code"])
}

func TestCorrectingAnOlderPositionLeavesTheVesselWhereItIs(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10,"location":{"facility_code":"NLRTM"}}`)
	older := env.latestPositionID(t, vessel["id"])
	moved := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.tracker, `{"location":{"facility_code":"SGSIN"}}`)
	require.Equal(t, http.StatusOK, moved.Code, moved.Body.String())

	rec := env.do(http.MethodPost, vesselPath(vessel, "/positions/", older.String(), "/correction"), env.tracker,
		`{"location":{"facility_code":"BEANR"},"note":"it left from Antwerp"}`)

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	read := decodeBody(t, env.do(http.MethodGet, vesselPath(vessel), env.fleetAdmin, ""))
	assert.Equal(t, "SGSIN", read["location"].(map[string]any)["facility_code"])
	assert.InDelta(t, 2.0, read["version"], 0)
}

func TestCorrectPositionRefusals(t *testing.T) {
	env := newVesselEnv(t)
	vessel := env.createVessel(t, `{"name":"Aurora","capacity_tonnes":10,"location":{"facility_code":"NLRTM"}}`)
	other := env.createVessel(t, `{"name":"Borealis","capacity_tonnes":10,"location":{"facility_code":"SGSIN"}}`)
	ofOther := env.latestPositionID(t, other["id"])
	tests := []struct {
		name       string
		key        string
		positionID string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"a viewer may not correct", env.viewerA, ofOther.String(), `{"location":{"facility_code":"BEANR"},"note":"x"}`,
			http.StatusForbidden, "auth.forbidden"},
		{"a position of another vessel", env.tracker, ofOther.String(), `{"location":{"facility_code":"BEANR"},"note":"x"}`,
			http.StatusNotFound, "position.not_found"},
		{"no note", env.tracker, ofOther.String(), `{"location":{"facility_code":"BEANR"}}`,
			http.StatusUnprocessableEntity, "validation.failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodPost, vesselPath(vessel, "/positions/", tt.positionID, "/correction"), tt.key, tt.body)

			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			assert.Equal(t, tt.wantCode, decodeProblem(t, rec)["code"])
		})
	}
}
