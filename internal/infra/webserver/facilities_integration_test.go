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
	"github.com/mayckol/gofloat/internal/infra/webserver"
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
	repo := database.NewAPIAccessRepository(pool)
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

	facilities := webserver.NewFacilities(service.NewFacilities(
		database.NewFacilityRepository(pool), database.NewTxManager(pool), time.Now))
	env.srv = webserver.New(dbAuthOptions(snapshot, time.Now, facilities.Routes))
	return env
}

func (env facilityEnv) do(method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	req.Header.Set("X-API-Key", key)
	req.Header.Set("Content-Type", "application/json")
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
			http.StatusUnprocessableEntity, "validation.failed", []string{"owner_client_id"}},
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
