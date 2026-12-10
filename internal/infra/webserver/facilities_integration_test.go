//go:build integration

package webserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/routes"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
)

// facilityEnv is the API as cmd/api builds it, on a migrated database, with a key per caller.
type facilityEnv struct {
	srv        *webserver.Server
	clientA    uuid.UUID
	viewerA    string // customer A
	viewerB    string // customer B
	tracker    string // platform system with internal:read
	fleetAdmin string
}

func newFacilityEnv(t *testing.T) facilityEnv {
	t.Helper()
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	clientA := dbAuthClient(t, repo, "acme", entity.RoleViewer)
	clientB := dbAuthClient(t, repo, "globex", entity.RoleViewer)
	tracker := dbAuthClient(t, repo, "platform-tracker", entity.RoleTracker)
	fleetAdmin := dbAuthClient(t, repo, "platform-fleet", entity.RoleFleetAdmin)
	env := facilityEnv{clientA: clientA.ID}
	env.viewerA, _ = dbAuthKey(t, repo, clientA.ID)
	env.viewerB, _ = dbAuthKey(t, repo, clientB.ID)
	env.tracker, _ = dbAuthKey(t, repo, tracker.ID)
	env.fleetAdmin, _ = dbAuthKey(t, repo, fleetAdmin.ID)
	snapshot := dbAuthSnapshot(t, repo, time.Minute, 2*time.Minute)

	facilities := handlers.NewFacilities(service.NewFacilities(
		repository.NewFacilityRepository(pool), database.NewTxManager(pool), time.Now))
	env.srv = webserver.New(dbAuthOptions(snapshot, time.Now, routes.Mount(routes.Handlers{
		Facilities: facilities, Vessels: &handlers.Vessels{}, Cargoes: &handlers.Cargoes{}, Tracking: &handlers.Tracking{},
	})))
	return env
}

// do sends one request with key and, when one is given, ifMatch as the If-Match header.
func (env facilityEnv) do(method, path, key, body string, ifMatch ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Content-Type", "application/json")
	for _, value := range ifMatch {
		req.Header.Set("If-Match", value)
	}
	rec, _ := serveRequest(env.srv, zapcore.WarnLevel, req)
	return rec
}

// createWarehouseOfA stores ACME-WH01, a private warehouse of client A, and fails the test otherwise.
func (env facilityEnv) createWarehouseOfA(t *testing.T) {
	t.Helper()
	rec := env.do(http.MethodPost, "/api/v1/facilities", env.fleetAdmin, warehouseBody("ACME-WH01", "Acme Warehouse 1", env.clientA))
	require.Equal(t, http.StatusCreated, rec.Code, "create: %s", rec.Body)
}

func warehouseBody(code, name string, owner uuid.UUID) string {
	return `{"code":"` + code + `","name":"` + name + `","kind":"warehouse",` +
		`"latitude":51.9,"longitude":4.1,"owner_client_id":"` + owner.String() + `"}`
}

func TestCreateFacilityStoresItAndAnswersWithLocationAndETag(t *testing.T) {
	env := newFacilityEnv(t)

	rec := env.do(http.MethodPost, "/api/v1/facilities", env.fleetAdmin, warehouseBody("ACME-WH01", "Acme Warehouse 1", env.clientA))

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, "/api/v1/facilities/ACME-WH01", rec.Header().Get("Location"))
	assert.Equal(t, `"1"`, rec.Header().Get("ETag"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "ACME-WH01", body["code"])
	assert.Equal(t, "warehouse", body["kind"])
	assert.Equal(t, env.clientA.String(), body["owner_client_id"])
	assert.Equal(t, true, body["active"])
	assert.InDelta(t, 51.9, body["latitude"], 1e-9)

	stored := env.do(http.MethodGet, "/api/v1/facilities/ACME-WH01", env.viewerA, "")
	require.Equal(t, http.StatusOK, stored.Code, stored.Body.String())
}

func TestCreateFacilityRefusals(t *testing.T) {
	env := newFacilityEnv(t)
	env.createWarehouseOfA(t)
	tests := []struct {
		name       string
		key        string
		body       string
		wantStatus int
		wantCode   string
		wantFields []string
	}{
		{"a viewer may not create", env.viewerA, warehouseBody("ACME-WH02", "Acme Warehouse 2", env.clientA),
			http.StatusForbidden, "auth.forbidden", nil},
		{"a taken code", env.fleetAdmin, warehouseBody("ACME-WH01", "Another name", env.clientA),
			http.StatusConflict, "facility.code_taken", nil},
		{"a seeded seaport code", env.fleetAdmin, `{"code":"NLRTM","name":"Rotterdam Two","kind":"seaport","latitude":1,"longitude":1}`,
			http.StatusConflict, "facility.code_taken", nil},
		{"an active name in another case", env.fleetAdmin, warehouseBody("ACME-WH02", "ACME WAREHOUSE 1", env.clientA),
			http.StatusConflict, "facility.name_taken", nil},
		{"an unknown owner", env.fleetAdmin, warehouseBody("ACME-WH02", "Acme Warehouse 2", uuid.New()),
			http.StatusUnprocessableEntity, "facility.owner_not_found", []string{"owner_client_id"}},
		{"missing and invalid fields", env.fleetAdmin, `{"code":"x","name":" ","kind":"castle","longitude":200}`,
			http.StatusUnprocessableEntity, "validation.failed", []string{"code", "kind", "latitude", "longitude", "name"}},
		{"an unknown field", env.fleetAdmin, `{"code":"ACME-WH02","colour":"red"}`,
			http.StatusBadRequest, "request.malformed", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodPost, "/api/v1/facilities", tt.key, tt.body)

			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			problem := decodeProblem(t, rec)
			assert.Equal(t, tt.wantCode, problem["code"])
			if tt.wantFields != nil {
				assert.Equal(t, tt.wantFields, problemFields(t, problem))
			}
			assert.NotContains(t, rec.Body.String(), "castle", "a rejected value is never echoed")
		})
	}
}

func TestGetFacilityShowsAPrivateFacilityOnlyToItsOwnerAndInternalRead(t *testing.T) {
	env := newFacilityEnv(t)
	env.createWarehouseOfA(t)
	tests := []struct {
		name       string
		key        string
		path       string
		wantStatus int
		wantCode   string
	}{
		{"a public seaport, any customer", env.viewerB, "/api/v1/facilities/NLRTM", http.StatusOK, ""},
		{"the private warehouse, its owner", env.viewerA, "/api/v1/facilities/ACME-WH01", http.StatusOK, ""},
		{"the private warehouse, internal:read", env.tracker, "/api/v1/facilities/ACME-WH01", http.StatusOK, ""},
		{"the private warehouse, another customer", env.viewerB, "/api/v1/facilities/ACME-WH01", http.StatusNotFound, "facility.not_found"},
		{"an unknown code", env.viewerA, "/api/v1/facilities/NOPE1", http.StatusNotFound, "facility.not_found"},
		{"a malformed code", env.viewerA, "/api/v1/facilities/a", http.StatusUnprocessableEntity, "validation.failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodGet, tt.path, tt.key, "")

			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			if tt.wantCode != "" {
				assert.Equal(t, tt.wantCode, decodeProblem(t, rec)["code"])
				return
			}
			assert.Equal(t, `"1"`, rec.Header().Get("ETag"))
		})
	}
}

// problemFields lists the field of every entry of a problem's errors, in the order sent.
func problemFields(t *testing.T, problem map[string]any) []string {
	t.Helper()
	entries, ok := problem["errors"].([]any)
	require.True(t, ok, "errors is an array: %v", problem)
	fields := make([]string, 0, len(entries))
	for _, e := range entries {
		fields = append(fields, e.(map[string]any)["field"].(string))
	}
	return fields
}

func TestAFleetAdminEditsDeactivatesAndReactivatesAWarehouseWithIfMatch(t *testing.T) {
	env := newFacilityEnv(t)
	env.createWarehouseOfA(t)
	const path = "/api/v1/facilities/ACME-WH01"
	edit := `{"name":"Acme Main Warehouse","latitude":0}`

	missing := env.do(http.MethodPatch, path, env.fleetAdmin, edit)
	require.Equal(t, http.StatusPreconditionRequired, missing.Code, missing.Body.String())
	assert.Equal(t, "precondition.required", decodeProblem(t, missing)["code"])

	edited := env.do(http.MethodPatch, path, env.fleetAdmin, edit, `"1"`)
	require.Equal(t, http.StatusOK, edited.Code, edited.Body.String())
	assert.Equal(t, `"2"`, edited.Header().Get("ETag"))
	body := decodeFacility(t, edited)
	assert.Equal(t, "Acme Main Warehouse", body["name"])
	assert.Equal(t, "warehouse", body["kind"], "a field left out stays")
	assert.InDelta(t, 0, body["latitude"], 1e-9)

	stale := env.do(http.MethodPatch, path, env.fleetAdmin, edit, `"1"`)
	require.Equal(t, http.StatusPreconditionFailed, stale.Code, stale.Body.String())
	assert.Equal(t, "precondition.failed", decodeProblem(t, stale)["code"])

	deactivated := env.do(http.MethodPost, path+"/deactivate", env.fleetAdmin, "", `"2"`)
	require.Equal(t, http.StatusOK, deactivated.Code, deactivated.Body.String())
	assert.Equal(t, `"3"`, deactivated.Header().Get("ETag"))
	assert.Equal(t, false, decodeFacility(t, deactivated)["active"])

	again := env.do(http.MethodPost, path+"/deactivate", env.fleetAdmin, "", `"2"`)
	require.Equal(t, http.StatusOK, again.Code, "a retry after a lost answer: %s", again.Body)
	assert.Equal(t, `"3"`, again.Header().Get("ETag"), "a second deactivation changes nothing")

	noHeader := env.do(http.MethodPost, path+"/reactivate", env.fleetAdmin, "")
	require.Equal(t, http.StatusPreconditionRequired, noHeader.Code, noHeader.Body.String())

	reactivated := env.do(http.MethodPost, path+"/reactivate", env.fleetAdmin, "", `"3"`)
	require.Equal(t, http.StatusOK, reactivated.Code, reactivated.Body.String())
	assert.Equal(t, `"4"`, reactivated.Header().Get("ETag"))
	assert.Equal(t, true, decodeFacility(t, reactivated)["active"])
}

func TestEditFacilityRefusals(t *testing.T) {
	env := newFacilityEnv(t)
	env.createWarehouseOfA(t)
	tests := []struct {
		name       string
		key        string
		path       string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"a viewer may not edit", env.viewerA, "/api/v1/facilities/ACME-WH01", `{"name":"X"}`, http.StatusForbidden, "auth.forbidden"},
		{"an unknown facility", env.fleetAdmin, "/api/v1/facilities/NOPE1", `{"name":"X"}`, http.StatusNotFound, "facility.not_found"},
		{"the active name of another facility", env.fleetAdmin, "/api/v1/facilities/ACME-WH01", `{"name":"rotterdam"}`, http.StatusConflict, "facility.name_taken"},
		{"an invalid kind before If-Match", env.fleetAdmin, "/api/v1/facilities/ACME-WH01", `{"kind":"castle"}`, http.StatusUnprocessableEntity, "validation.failed"},
		{"the code cannot change", env.fleetAdmin, "/api/v1/facilities/ACME-WH01", `{"code":"ACME-WH09"}`, http.StatusBadRequest, "request.malformed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(http.MethodPatch, tt.path, tt.key, tt.body, `"1"`)

			require.Equal(t, tt.wantStatus, rec.Code, rec.Body.String())
			assert.Equal(t, tt.wantCode, decodeProblem(t, rec)["code"])
		})
	}
}

func TestListFacilitiesShowsWhatTheCallerMaySee(t *testing.T) {
	env := newFacilityEnv(t)
	env.createWarehouseOfA(t)

	tests := []struct {
		name      string
		key       string
		query     string
		wantCodes []string
	}{
		{"the owner sees its warehouse", env.viewerA, "?kind=warehouse", []string{"ACME-WH01"}},
		{"another customer does not", env.viewerB, "?kind=warehouse", []string{}},
		{"internal:read sees it", env.tracker, "?kind=warehouse", []string{"ACME-WH01"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codes, next := env.listPage(t, tt.key, tt.query)

			assert.Equal(t, tt.wantCodes, codes)
			assert.Nil(t, next)
		})
	}
}

func TestListFacilitiesPagesByCodeAndHidesInactiveUnlessAsked(t *testing.T) {
	env := newFacilityEnv(t)

	first, next := env.listPage(t, env.viewerA, "?limit=15")
	require.Len(t, first, 15)
	require.NotNil(t, next)
	second, last := env.listPage(t, env.viewerA, "?limit=15&cursor="+*next)
	assert.Len(t, second, 5, "the 20 seeded seaports")
	assert.Nil(t, last)
	all := append(first, second...)
	assert.IsIncreasing(t, all, "sorted by code with no repeat")

	deactivated := env.do(http.MethodPost, "/api/v1/facilities/NLRTM/deactivate", env.fleetAdmin, "", `"1"`)
	require.Equal(t, http.StatusOK, deactivated.Code, deactivated.Body.String())
	active, _ := env.listPage(t, env.viewerA, "?limit=100")
	assert.NotContains(t, active, "NLRTM")
	withInactive, _ := env.listPage(t, env.viewerA, "?limit=100&include_inactive=true")
	assert.Contains(t, withInactive, "NLRTM")
}

func TestListFacilitiesRefusesABadQuery(t *testing.T) {
	env := newFacilityEnv(t)
	rec := env.do(http.MethodGet, "/api/v1/facilities?limit=500&kind=castle&cursor=!!&include_inactive=maybe", env.viewerA, "")

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	problem := decodeProblem(t, rec)
	assert.Equal(t, []string{"cursor", "include_inactive", "kind", "limit"}, problemFields(t, problem))
	assert.NotContains(t, rec.Body.String(), "castle")
	assert.NotContains(t, rec.Body.String(), "maybe")
}

// listPage lists facilities with query and returns their codes and the next cursor.
func (env facilityEnv) listPage(t *testing.T, key, query string) ([]string, *string) {
	t.Helper()
	rec := env.do(http.MethodGet, "/api/v1/facilities"+query, key, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var page struct {
		Data []struct {
			Code string `json:"code"`
		} `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
	codes := make([]string, 0, len(page.Data))
	for _, f := range page.Data {
		codes = append(codes, f.Code)
	}
	return codes, page.NextCursor
}

func decodeFacility(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return body
}
