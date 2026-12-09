//go:build integration

package webserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/routes"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
)

const cargoPath = "/api/v1/cargoes"
const door = `{"latitude":12.345678,"longitude":-98.765432}`

type cargoEnv struct {
	vesselEnv
	observer                    *pgxpool.Pool
	spans                       *tracetest.SpanRecorder
	ownerB                      uuid.UUID
	operatorA, operatorB, admin string
	adminID                     uuid.UUID
	clock                       *atomic.Pointer[time.Time]
	operatorAExpiry             time.Time
	fleetExpiry                 time.Time
	fleetID                     uuid.UUID
	keys                        *database.KeySnapshot
}

func newCargoEnv(t *testing.T) cargoEnv {
	t.Helper()
	observer, url := testdb.New(t)
	auth := repository.NewAPIAccessRepository(observer)
	a := dbAuthClient(t, auth, "operator-a", entity.RoleOperator)
	b := dbAuthClient(t, auth, "operator-b", entity.RoleOperator)
	admin := dbAuthClient(t, auth, "admin", entity.RoleAdmin)
	env := cargoEnv{
		vesselEnv: vesselEnv{facilityEnv: facilityEnv{clientA: a.ID}},
		observer:  observer, ownerB: b.ID, adminID: admin.ID,
	}
	operatorA, keyA := dbAuthKey(t, auth, a.ID)
	env.operatorA, env.operatorAExpiry = operatorA, keyA.ExpiresAt
	env.operatorB, _ = dbAuthKey(t, auth, b.ID)
	env.admin, _ = dbAuthKey(t, auth, admin.ID)
	env.viewerA, _ = dbAuthKey(t, auth, dbAuthClient(t, auth, "viewer", entity.RoleViewer).ID)
	env.tracker, _ = dbAuthKey(t, auth, dbAuthClient(t, auth, "tracker", entity.RoleTracker).ID)
	env.fleetID = dbAuthClient(t, auth, "fleet", entity.RoleFleetAdmin).ID
	fleetAdmin, fleetKey := dbAuthKey(t, auth, env.fleetID)
	env.fleetAdmin, env.fleetExpiry = fleetAdmin, fleetKey.ExpiresAt
	env.keys = dbAuthSnapshot(t, auth, dbAuthInterval, 2*time.Minute)
	// Keep timestamps tied for pagination and let lock tests advance time without sleeping.
	env.clock = new(atomic.Pointer[time.Time])
	start := keyA.ExpiresAt.Add(-time.Minute)
	env.clock.Store(&start)
	now := func() time.Time { return *env.clock.Load() }
	opts, spans, _ := withTelemetry(dbAuthOptions(env.keys, now, nil))
	pool, err := database.NewPool(database.PoolOptions{URL: url, MaxConns: 4, TracerProvider: opts.TracerProvider})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	env.pool, env.spans = pool, spans
	tx := database.NewTxManager(pool)
	facilities := service.NewFacilities(repository.NewFacilityRepository(pool), tx, time.Now)
	vessels := repository.NewVesselRepository(pool)
	opts.Routes = routes.Mount(routes.Handlers{
		Facilities: handlers.NewFacilities(facilities),
		Vessels:    handlers.NewVessels(service.NewVessels(vessels, facilities, tx, env.keys, now)),
		Cargoes:    handlers.NewCargoes(service.NewCargoes(repository.NewCargoRepository(pool), vessels, facilities, tx, env.keys, now)),
	})
	env.srv = webserver.New(opts)
	return env
}

func cargoRequest(vessel any, weight string) string {
	return fmt.Sprintf(`{"description":"Grain","weight_tonnes":%s,"vessel_id":%q,"origin":%s,"destination":%s}`, weight, vessel, door, door)
}

func (env cargoEnv) book(t *testing.T, operator string, vessel any, weight string) string {
	t.Helper()
	rec := env.do(http.MethodPost, cargoPath, operator, cargoRequest(vessel, weight))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	return rec.Header().Get("Location")
}

func (env cargoEnv) cargo(t *testing.T, path, key string) map[string]any {
	t.Helper()
	rec := env.do(http.MethodGet, path, key, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return decodeBody(t, rec)
}

func (env cargoEnv) load(t *testing.T, vessel any, want string) {
	t.Helper()
	assert.Equal(t, want, env.activeLoad(t, vessel), "committed active load for vessel %s", vessel)
}

func (env cargoEnv) activeLoad(t *testing.T, vessel any) string {
	t.Helper()
	var load string
	err := env.observer.QueryRow(t.Context(), `
		SELECT coalesce(sum(weight_tonnes), 0)::numeric(15,3)::text FROM cargoes
		WHERE vessel_id = $1 AND status IN ('pending', 'in_transit')`, vessel).Scan(&load)
	require.NoError(t, err)
	return load
}

func (env cargoEnv) setStatus(t *testing.T, path string, status entity.CargoStatus) {
	t.Helper()
	_, err := env.pool.Exec(t.Context(), `UPDATE cargoes SET status = $2 WHERE id = $1`, strings.TrimPrefix(path, cargoPath+"/"), string(status))
	require.NoError(t, err)
}

func cargoProblem(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) map[string]any {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	body := decodeBody(t, rec)
	assert.Equal(t, code, body["code"], rec.Body.String())
	assert.Empty(t, rec.Header().Get("ETag"))
	return body
}

func TestCargoReadsRejectAKeyThatExpiresWhileWaitingForAConnection(t *testing.T) {
	for _, tt := range []struct {
		name       string
		collection bool
	}{{"get", false}, {"list", true}} {
		t.Run(tt.name, func(t *testing.T) {
			env := newCargoEnv(t)
			vessel := env.createVessel(t, `{"name":"Blocked read","capacity_tonnes":10}`)
			path := env.book(t, env.operatorA, vessel["id"], "7")
			if tt.collection {
				path = cargoPath
			}

			conns := make([]*pgxpool.Conn, env.pool.Config().MaxConns)
			for i := range conns {
				conn, err := env.pool.Acquire(t.Context())
				require.NoError(t, err)
				defer conn.Release()
				conns[i] = conn
			}
			env.spans.Reset()
			reply := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				defer close(reply)
				reply <- env.do(http.MethodGet, path, env.operatorA, "")
			}()
			t.Cleanup(func() { <-reply })

			// With every connection held, the acquire span marks an authenticated read entering the pool.
			require.Eventually(t, func() bool {
				return slices.ContainsFunc(env.spans.Started(), func(span sdktrace.ReadWriteSpan) bool {
					return span.Name() == "pool.acquire"
				})
			}, 3*time.Second, 10*time.Millisecond, "cargo read never reached the connection pool")
			env.clock.Store(&env.operatorAExpiry)
			conns[0].Release()

			rec := <-reply
			body := cargoProblem(t, rec, http.StatusUnauthorized, "auth.unauthenticated")
			assert.Equal(t, `ApiKey realm="gofloat"`, rec.Header().Get("WWW-Authenticate"))
			assert.Equal(t, map[string]any{
				"type": "about:blank", "title": "Unauthorized", "status": float64(http.StatusUnauthorized),
				"detail": "Authentication is required.", "code": "auth.unauthenticated",
				"request_id": rec.Header().Get("X-Request-ID"),
			}, body)
		})
	}
}

func TestCargoValidatesBothEndpointsAndPreservesSnapshots(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Snapshot","capacity_tonnes":30}`)
	env.createWarehouseOfA(t)
	for _, field := range []string{"origin", "destination"} {
		for _, tt := range []struct{ name, input, code string }{
			{"missing", "", "validation.failed"},
			{"null", "null", "validation.failed"},
			{"empty", "{}", "validation.failed"},
			{"half-pair", `{"latitude":0}`, "validation.failed"},
			{"facility with null latitude", `{"facility_code":"ACME-WH01","latitude":null}`, "validation.failed"},
			{"bad latitude", `{"latitude":-90.000001,"longitude":0}`, "validation.failed"},
			{"bad longitude", `{"latitude":0,"longitude":180.000001}`, "validation.failed"},
			{"tiny excess precision", `{"latitude":0.000000000001,"longitude":0}`, "validation.failed"},
			{"unknown code with coordinates", `{"latitude":1,"longitude":2,"facility_code":"UNKNOWN-01"}`, "location.facility_not_found"},
		} {
			t.Run(field+"/"+tt.name, func(t *testing.T) {
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal([]byte(cargoRequest(vessel["id"], "1")), &fields))
				if tt.input == "" {
					delete(fields, field)
				} else {
					fields[field] = json.RawMessage(tt.input)
				}
				body, err := json.Marshal(fields)
				require.NoError(t, err)
				rec := env.do(http.MethodPost, cargoPath, env.operatorA, string(body))
				cargoProblem(t, rec, http.StatusUnprocessableEntity, tt.code)
			})
		}
	}
	boundary := `{"latitude":-90,"longitude":180,"facility_code":"ACME-WH01"}`
	named := `{"facility_code":"ACME-WH01"}`
	body := strings.Replace(cargoRequest(vessel["id"], "1"), door, boundary, 1)
	body = strings.Replace(body, door, named, 1)
	created := env.do(http.MethodPost, cargoPath, env.operatorA, body)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	path := created.Header().Get("Location")
	booking := decodeBody(t, created)
	assert.Equal(t, map[string]any{"latitude": -90.0, "longitude": 180.0, "facility_code": "ACME-WH01"}, booking["origin"])
	assert.Equal(t, map[string]any{"latitude": 51.9, "longitude": 4.1, "facility_code": "ACME-WH01"}, booking["destination"])
	for _, field := range []string{"origin", "destination"} {
		for _, invalid := range []string{
			"null",
			`{"facility_code":"ACME-WH01","latitude":null}`,
		} {
			rejected := env.do(http.MethodPatch, path, env.operatorA, fmt.Sprintf(`{%q:%s}`, field, invalid), `"1"`)
			cargoProblem(t, rejected, http.StatusUnprocessableEntity, "validation.failed")
			assert.Equal(t, booking, env.cargo(t, path, env.operatorA), "%s %s", field, invalid)
		}
	}

	require.Equal(t, http.StatusOK, env.do(http.MethodPatch, "/api/v1/facilities/ACME-WH01", env.fleetAdmin,
		`{"latitude":52,"longitude":5}`, `"1"`).Code)
	edit := env.do(http.MethodPatch, path, env.operatorA, `{"description":" New manifest "}`, `"1"`)
	require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())
	persisted := env.cargo(t, path, env.operatorA)
	assert.Equal(t, booking["origin"], persisted["origin"])
	assert.Equal(t, booking["destination"], persisted["destination"])
	assert.Equal(t, "New manifest", persisted["description"])
	assert.Equal(t, decodeBody(t, edit), persisted)
}

func TestCargoHidesForeignBookingsAndPrivateEndpoints(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Privacy","capacity_tonnes":10}`)
	env.createWarehouseOfA(t)
	require.Equal(t, http.StatusCreated, env.do(http.MethodPost, "/api/v1/facilities", env.fleetAdmin,
		warehouseBody("GLOBEX-WH01", "Globex Warehouse", env.ownerB)).Code)
	pathA := env.book(t, env.operatorA, vessel["id"], "1")
	pathB := env.book(t, env.operatorB, vessel["id"], "2")
	original := env.cargo(t, pathB, env.operatorB)
	missing := cargoPath + "/" + uuid.NewString()

	notFound := cargoProblem(t, env.do(http.MethodGet, missing, env.operatorA, ""), http.StatusNotFound, "cargo.not_found")
	for _, tt := range []struct{ method, suffix, body string }{
		{http.MethodGet, "", ""},
		{http.MethodPatch, "", `{"description":"Cross-owner"}`},
		{http.MethodPost, "/cancel", ""},
	} {
		rec := env.do(tt.method, pathB+tt.suffix, env.operatorA, tt.body, `"99"`)
		foreign := cargoProblem(t, rec, http.StatusNotFound, "cargo.not_found")
		assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
		assert.Equal(t, notFound["detail"], foreign["detail"])
	}
	pageA := env.do(http.MethodGet, cargoPath, env.operatorA, "")
	itemA := env.do(http.MethodGet, pathA, env.operatorA, "")
	for _, rec := range []*httptest.ResponseRecorder{pageA, itemA} {
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	}
	bookingA := decodeBody(t, itemA)
	assert.Equal(t, []any{bookingA}, decodeBody(t, pageA)["data"])
	assert.ElementsMatch(t, []any{bookingA, original}, env.cargo(t, cargoPath, env.tracker)["data"])

	for _, tt := range []struct{ field, input string }{
		{"origin", `{"facility_code":"ACME-WH01"}`},
		{"destination", `{"facility_code":"ACME-WH01","latitude":51.9,"longitude":4.1}`},
	} {
		rec := env.do(http.MethodPatch, pathB, env.admin, fmt.Sprintf(`{%q:%s}`, tt.field, tt.input), `"1"`)
		cargoProblem(t, rec, http.StatusUnprocessableEntity, "location.facility_not_found")
	}
	deactivate := env.do(http.MethodPost, "/api/v1/facilities/ACME-WH01/deactivate", env.fleetAdmin, "", `"1"`)
	require.Equal(t, http.StatusOK, deactivate.Code, deactivate.Body.String())
	inactive := env.do(http.MethodPatch, pathB, env.admin, `{"origin":{"facility_code":"ACME-WH01"}}`, `"1"`)
	cargoProblem(t, inactive, http.StatusUnprocessableEntity, "location.facility_not_found")
	inactiveForOwner := env.do(http.MethodPatch, pathA, env.operatorA, `{"destination":{"facility_code":"ACME-WH01"}}`, `"1"`)
	cargoProblem(t, inactiveForOwner, http.StatusUnprocessableEntity, "location.facility_inactive")
	assert.Equal(t, original, env.cargo(t, pathB, env.operatorB))
	assert.Equal(t, []any{original}, env.cargo(t, cargoPath, env.operatorB)["data"])
	env.load(t, vessel["id"], "3.000")

	edit := env.do(http.MethodPatch, pathB, env.admin, `{"destination":{"facility_code":"GLOBEX-WH01"}}`, `"1"`)
	require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())
	assert.Equal(t, `"2"`, edit.Header().Get("ETag"))
	changed := env.cargo(t, pathB, env.operatorB)
	assert.Equal(t, map[string]any{"latitude": 51.9, "longitude": 4.1, "facility_code": "GLOBEX-WH01"}, changed["destination"])
	assert.Equal(t, env.ownerB.String(), changed["owner_client_id"])
	assert.Equal(t, env.ownerB.String(), changed["created_by"])
	assert.Equal(t, env.adminID.String(), changed["updated_by"])
	cancel := env.do(http.MethodPost, pathB+"/cancel", env.admin, "{}", `"2"`)
	require.Equal(t, http.StatusOK, cancel.Code, cancel.Body.String())
	assert.Equal(t, "cancelled", decodeBody(t, cancel)["status"])
	assert.Equal(t, env.ownerB.String(), decodeBody(t, cancel)["owner_client_id"])
}

func TestCargoRoutesEnforceWriteGrantsAndRejectServerOwnedFields(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Grants","capacity_tonnes":10}`)
	body := cargoRequest(vessel["id"], "1")
	path := env.book(t, env.operatorA, vessel["id"], "1")
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodPost, cargoPath, body},
		{http.MethodPatch, path, `{"description":"Revised"}`},
		{http.MethodPost, path + "/cancel", ""},
	} {
		cargoProblem(t, env.do(tt.method, tt.path, "", tt.body, `"1"`), http.StatusUnauthorized, "auth.unauthenticated")
		for _, key := range []string{env.viewerA, env.tracker, env.fleetAdmin} {
			cargoProblem(t, env.do(tt.method, tt.path, key, tt.body, `"1"`), http.StatusForbidden, "auth.forbidden")
		}
	}
	for _, field := range []string{`"owner_client_id":"` + env.ownerB.String() + `"`, `"status":"delivered"`} {
		cargoProblem(t, env.do(http.MethodPost, cargoPath, env.operatorA, strings.TrimSuffix(body, "}")+","+field+"}"),
			http.StatusBadRequest, "request.malformed")
		cargoProblem(t, env.do(http.MethodPatch, path, env.operatorA, "{"+field+"}", `"1"`),
			http.StatusBadRequest, "request.malformed")
	}
	env.load(t, vessel["id"], "1.000")
	assert.Equal(t, float64(1), env.cargo(t, path, env.operatorA)["version"])
}

func TestCargoTelemetryExcludesCoordinatesFromAcceptedAndRejectedRequests(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Telemetry","capacity_tonnes":10,"location":`+door+`}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	for _, tt := range []struct {
		method, path, tag, body string
		status                  int
	}{
		{http.MethodPost, cargoPath, "", cargoRequest(vessel["id"], "1"), http.StatusCreated},
		{http.MethodPost, cargoPath, "", strings.ReplaceAll(cargoRequest(vessel["id"], "1"), "-98.765432", "-198.765432"), http.StatusUnprocessableEntity},
		{http.MethodPatch, path, `"1"`, `{"origin":` + door + `}`, http.StatusOK},
		{http.MethodPatch, path, `"2"`, `{"destination":` + strings.Replace(door, "-98.765432", "-198.765432", 1) + `}`, http.StatusUnprocessableEntity},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, strings.NewReader(tt.body))
		req.Header.Set("X-API-Key", env.operatorA)
		req.Header.Set("If-Match", tt.tag)
		var logs bytes.Buffer
		log := zap.New(logger.NewCore(zapcore.DebugLevel, &logs))
		rec := httptest.NewRecorder()
		env.srv.Handler().ServeHTTP(rec, req.WithContext(logger.WithContext(req.Context(), log)))
		require.Equal(t, tt.status, rec.Code, rec.Body.String())
		require.NotEmpty(t, logs.String(), "request produced an access log")
		for _, value := range []string{"12.345678", "-98.765432", "-198.765432"} {
			assert.NotContains(t, logs.String(), value)
			if tt.status == http.StatusUnprocessableEntity {
				assert.NotContains(t, rec.Body.String(), value)
			}
		}
	}
	assert.Equal(t, map[string]any{"latitude": 12.345678, "longitude": -98.765432, "facility_code": nil},
		env.cargo(t, path, env.operatorA)["origin"])
	assert.Equal(t, map[string]any{"facility_code": nil}, env.cargo(t, vesselPath(vessel), env.operatorA)["location"])
	for _, span := range env.spans.Ended() {
		diagnostics := fmt.Sprint(span.Attributes(), span.Events())
		assert.NotContains(t, diagnostics, "12.345678")
		assert.NotContains(t, diagnostics, "-98.765432")
		assert.NotContains(t, diagnostics, "-198.765432")
	}
}

func TestCargoRejectsUnavailableTargetAndKeepsSourceReservation(t *testing.T) {
	env := newCargoEnv(t)
	source := env.createVessel(t, `{"name":"Source","capacity_tonnes":10}`)
	retired := env.createVessel(t, `{"name":"Retired","capacity_tonnes":10}`)
	require.Equal(t, http.StatusNoContent, env.do(http.MethodDelete, vesselPath(retired), env.fleetAdmin, "", `"1"`).Code)
	path := env.book(t, env.operatorA, source["id"], "10")
	before := env.cargo(t, path, env.operatorA)
	for _, tt := range []struct {
		target any
		code   string
	}{
		{uuid.NewString(), "cargo.vessel_not_found"},
		{retired["id"], "vessel.deleted"},
	} {
		t.Run(tt.code, func(t *testing.T) {
			booking := env.do(http.MethodPost, cargoPath, env.operatorA, cargoRequest(tt.target, "1"))
			cargoProblem(t, booking, http.StatusUnprocessableEntity, tt.code)
			edit := env.do(http.MethodPatch, path, env.operatorA, fmt.Sprintf(`{"vessel_id":%q}`, tt.target), `"1"`)
			cargoProblem(t, edit, http.StatusUnprocessableEntity, tt.code)
			assert.Equal(t, before, env.cargo(t, path, env.operatorA))
			env.load(t, source["id"], "10.000")
		})
	}
}

func TestCargoPaginationScopesEveryFilteredPage(t *testing.T) {
	env := newCargoEnv(t)
	a := env.createVessel(t, `{"name":"First","capacity_tonnes":100}`)
	b := env.createVessel(t, `{"name":"Second","capacity_tonnes":100}`)
	older := env.book(t, env.operatorA, a["id"], "1")
	foreign := env.book(t, env.operatorB, a["id"], "1")
	env.setStatus(t, foreign, entity.CargoStatusCancelled)
	otherVessel := env.book(t, env.operatorA, b["id"], "1")
	env.setStatus(t, otherVessel, entity.CargoStatusCancelled)
	newer := env.book(t, env.operatorA, a["id"], "1")
	env.setStatus(t, older, entity.CargoStatusCancelled)
	env.setStatus(t, newer, entity.CargoStatusCancelled)
	pending := env.book(t, env.operatorA, a["id"], "1")

	for _, tt := range []struct {
		filter string
		order  []string
	}{
		{"", []string{pending, newer, otherVessel, older}},
		{"&status=cancelled", []string{newer, otherVessel, older}},
		{fmt.Sprintf("&vessel_id=%s", a["id"]), []string{pending, newer, older}},
		{fmt.Sprintf("&status=cancelled&vessel_id=%s", a["id"]), []string{newer, older}},
	} {
		t.Run(tt.filter, func(t *testing.T) {
			cursor := ""
			for i, path := range tt.order {
				page := env.cargo(t, cargoPath+"?limit=1"+tt.filter+"&cursor="+cursor, env.operatorA)
				assert.Equal(t, []any{env.cargo(t, path, env.operatorA)}, page["data"])
				if i == len(tt.order)-1 {
					next, found := page["next_cursor"]
					require.True(t, found, "the terminal page must include next_cursor")
					assert.Nil(t, next)
					continue
				}
				require.NotEmpty(t, page["next_cursor"])
				cursor = page["next_cursor"].(string)
			}
		})
	}
	for range 17 {
		env.book(t, env.operatorA, a["id"], "1")
	}
	page := env.cargo(t, cargoPath, env.operatorA)
	assert.Len(t, page["data"], 20)
	assert.NotNil(t, page["next_cursor"])
	page = env.cargo(t, cargoPath+"?limit=100", env.operatorA)
	assert.Len(t, page["data"], 21)
	next, found := page["next_cursor"]
	require.True(t, found, "the terminal page must include next_cursor")
	assert.Nil(t, next)
	cargoProblem(t, env.do(http.MethodGet, cargoPath+"?limit=101", env.operatorA, ""), http.StatusUnprocessableEntity, "validation.failed")
}

func TestCargoEditsHonorTheStatusAndFieldMatrix(t *testing.T) {
	env := newCargoEnv(t)
	source := env.createVessel(t, `{"name":"Source","capacity_tonnes":100}`)
	target := env.createVessel(t, `{"name":"Target","capacity_tonnes":100}`)
	for _, tt := range []struct {
		status  entity.CargoStatus
		body    string
		allowed bool
	}{
		{entity.CargoStatusPending, `{"description":" New cargo "}`, true},
		{entity.CargoStatusPending, fmt.Sprintf(`{"description":" New cargo ","vessel_id":%q,"weight_tonnes":2,"origin":{"latitude":5,"longitude":6},"destination":{"latitude":7,"longitude":8}}`, target["id"]), true},
		{entity.CargoStatusInTransit, `{"description":" New cargo "}`, true},
		{entity.CargoStatusInTransit, `{"description":" New cargo ","weight_tonnes":2}`, false},
		{entity.CargoStatusInTransit, fmt.Sprintf(`{"vessel_id":%q}`, target["id"]), false},
		{entity.CargoStatusInTransit, `{"origin":{"latitude":5,"longitude":6}}`, false},
		{entity.CargoStatusInTransit, `{"destination":{"latitude":7,"longitude":8}}`, false},
		{entity.CargoStatusDelivered, `{"description":" New cargo "}`, false},
		{entity.CargoStatusDelivered, `{"weight_tonnes":2}`, false},
		{entity.CargoStatusDelivered, fmt.Sprintf(`{"vessel_id":%q}`, target["id"]), false},
		{entity.CargoStatusDelivered, `{"origin":{"latitude":5,"longitude":6}}`, false},
		{entity.CargoStatusDelivered, `{"destination":{"latitude":7,"longitude":8}}`, false},
		{entity.CargoStatusCancelled, `{"description":" New cargo "}`, false},
		{entity.CargoStatusCancelled, `{"weight_tonnes":2}`, false},
		{entity.CargoStatusCancelled, fmt.Sprintf(`{"vessel_id":%q}`, target["id"]), false},
		{entity.CargoStatusCancelled, `{"origin":{"latitude":5,"longitude":6}}`, false},
		{entity.CargoStatusCancelled, `{"destination":{"latitude":7,"longitude":8}}`, false},
	} {
		t.Run(string(tt.status)+"/"+tt.body, func(t *testing.T) {
			path := env.book(t, env.operatorA, source["id"], "1")
			env.setStatus(t, path, tt.status)
			before := env.cargo(t, path, env.operatorA)
			sourceLoad, targetLoad := env.activeLoad(t, source["id"]), env.activeLoad(t, target["id"])
			rec := env.do(http.MethodPatch, path, env.operatorA, tt.body, `"1"`)
			persisted := env.cargo(t, path, env.operatorA)
			if !tt.allowed {
				cargoProblem(t, rec, http.StatusConflict, "cargo.not_editable")
				assert.Equal(t, before, persisted)
				env.load(t, source["id"], sourceLoad)
				env.load(t, target["id"], targetLoad)
				return
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, `"2"`, rec.Header().Get("ETag"))
			assert.Equal(t, decodeBody(t, rec), persisted)
			assert.Equal(t, "New cargo", persisted["description"])
			if strings.Contains(tt.body, "vessel_id") {
				assert.Equal(t, target["id"], persisted["vessel_id"])
				assert.Equal(t, float64(2), persisted["weight_tonnes"])
				assert.Equal(t, map[string]any{"latitude": 5.0, "longitude": 6.0, "facility_code": nil}, persisted["origin"])
				assert.Equal(t, map[string]any{"latitude": 7.0, "longitude": 8.0, "facility_code": nil}, persisted["destination"])
			}
		})
	}
}

func TestCargoCancellationIsReasonFreeAndOnlyPendingCanCancel(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Cancel","capacity_tonnes":10}`)
	path := env.book(t, env.operatorA, vessel["id"], "7")
	before := env.cargo(t, path, env.operatorA)
	cancelChunked := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path+"/cancel", io.NopCloser(strings.NewReader(body)))
		req.TransferEncoding = []string{"chunked"}
		req.Header.Set("X-API-Key", env.operatorA)
		req.Header.Set("If-Match", `"1"`)
		rec, _ := serveRequest(env.srv, zapcore.WarnLevel, req)
		return rec
	}
	for _, body := range []string{`{"note":""}`, `{"reason":""}`} {
		cargoProblem(t, cancelChunked(body), http.StatusBadRequest, "request.malformed")
		assert.Equal(t, before, env.cargo(t, path, env.operatorA))
		env.load(t, vessel["id"], "7.000")
	}
	rec := cancelChunked("")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, `"2"`, rec.Header().Get("ETag"))
	cancelled := decodeBody(t, rec)
	assert.Equal(t, "cancelled", cancelled["status"])
	assert.Equal(t, before["origin"], cancelled["origin"])
	assert.Equal(t, before["destination"], cancelled["destination"])
	assert.Equal(t, []any{cancelled}, env.cargo(t, cargoPath+"?status=cancelled", env.operatorA)["data"])
	env.load(t, vessel["id"], "0.000")
	env.book(t, env.operatorB, vessel["id"], "7")
	env.load(t, vessel["id"], "7.000")
	cargoProblem(t, env.do(http.MethodPost, path+"/cancel", env.operatorA, "", `"2"`), http.StatusConflict, "cargo.invalid_transition")
	for _, status := range []entity.CargoStatus{entity.CargoStatusInTransit, entity.CargoStatusDelivered} {
		path := env.book(t, env.operatorA, vessel["id"], "1")
		env.setStatus(t, path, status)
		cargoProblem(t, env.do(http.MethodPost, path+"/cancel", env.operatorA, "", `"1"`), http.StatusConflict, "cargo.invalid_transition")
		assert.Equal(t, string(status), env.cargo(t, path, env.operatorA)["status"])
	}
}

func TestCargoConditionalWritesRejectNullBodies(t *testing.T) {
	env := newCargoEnv(t)
	for _, tt := range []struct{ name, method, suffix string }{
		{"edit", http.MethodPatch, ""},
		{"cancel", http.MethodPost, "/cancel"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			vessel := env.createVessel(t, fmt.Sprintf(`{"name":%q,"capacity_tonnes":10}`, "Null body "+tt.name))
			path := env.book(t, env.operatorA, vessel["id"], "7")
			before := env.cargo(t, path, env.operatorA)
			rejected := env.do(tt.method, path+tt.suffix, env.operatorA, "null", `"1"`)
			cargoProblem(t, rejected, http.StatusBadRequest, "request.malformed")
			persisted := env.do(http.MethodGet, path, env.operatorA, "")
			require.Equal(t, http.StatusOK, persisted.Code, persisted.Body.String())
			assert.Equal(t, `"1"`, persisted.Header().Get("ETag"))
			assert.Equal(t, before, decodeBody(t, persisted))
			env.load(t, vessel["id"], "7.000")
		})
	}
}

// raceCargoRequests starts both HTTP operations together and returns each result in input order.
func raceCargoRequests(first, second func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	start := make(chan struct{})
	replies := [2]chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
	for i, request := range []func() *httptest.ResponseRecorder{first, second} {
		go func() {
			<-start
			replies[i] <- request()
		}()
	}
	close(start)
	return <-replies[0], <-replies[1]
}

// raceVesselWrites queues both requests on the same vessel before releasing the row lock.
// The first waiter gets the row first, while both requests still overlap.
func (env cargoEnv) raceVesselWrites(t *testing.T, vesselID any, cargoFirst bool, cargo, vessel func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	tx := env.holdVessel(t, vesselID)
	var requests sync.WaitGroup
	defer func() {
		_ = tx.Rollback(t.Context())
		requests.Wait()
	}()
	writes := []func() *httptest.ResponseRecorder{cargo, vessel}
	replies := []chan *httptest.ResponseRecorder{make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)}
	order := []int{0, 1}
	if !cargoFirst {
		order = []int{1, 0}
	}
	for i, index := range order {
		requests.Go(func() { replies[index] <- writes[index]() })
		env.waitForLocks(t, "vessels", "RowShareLock", i+1)
	}
	require.NoError(t, tx.Commit(t.Context()))
	return <-replies[0], <-replies[1]
}

func (env cargoEnv) holdVessel(t *testing.T, vesselID any) pgx.Tx {
	t.Helper()
	tx, err := env.observer.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	_, err = tx.Exec(t.Context(), "SELECT id FROM vessels WHERE id = $1 FOR UPDATE", vesselID)
	require.NoError(t, err)
	return tx
}

func (env cargoEnv) holdClient(t *testing.T, clientID uuid.UUID) pgx.Tx {
	t.Helper()
	tx, err := env.observer.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	_, err = tx.Exec(t.Context(), "SELECT id FROM api_clients WHERE id = $1 FOR UPDATE", clientID)
	require.NoError(t, err)
	return tx
}

func startLockedRequest(t *testing.T, blocker pgx.Tx, request func() *httptest.ResponseRecorder) <-chan *httptest.ResponseRecorder {
	t.Helper()
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		defer close(reply)
		reply <- request()
	}()
	t.Cleanup(func() {
		_ = blocker.Rollback(context.WithoutCancel(t.Context()))
		<-reply
	})
	return reply
}

func (env cargoEnv) waitForLocks(t *testing.T, relation, mode string, want int) {
	t.Helper()
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		var waiting int
		err := env.observer.QueryRow(t.Context(), `
			SELECT count(DISTINCT pid) FROM pg_locks
			WHERE relation = $1::text::regclass AND mode = $2
			  AND cardinality(pg_blocking_pids(pid)) > 0
		`, relation, mode).Scan(&waiting)
		if assert.NoError(collect, err) {
			assert.Equal(collect, want, waiting)
		}
	}, 3*time.Second, 10*time.Millisecond, "expected %d transactions waiting on %s with %s", want, relation, mode)
}

func TestCargoCancellationRejectsAKeyInvalidatedWhileWaiting(t *testing.T) {
	expire := func(_ *testing.T, env cargoEnv) { env.clock.Store(&env.operatorAExpiry) }
	for _, tt := range []struct {
		name       string
		duringSave bool
		invalidate func(*testing.T, cargoEnv)
	}{
		{"expired while locking vessel", false, expire},
		{"expired during update", true, expire},
		{"revoked while locking vessel", false, func(t *testing.T, env cargoEnv) {
			key, err := entity.ParseKey(env.operatorA)
			require.NoError(t, err)
			_, revoked, err := repository.NewAPIAccessRepository(env.observer).RevokeKey(t.Context(), key.KeyID, "test")
			require.NoError(t, err)
			require.True(t, revoked)
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				_, found, err := env.keys.Lookup(key.KeyID)
				assert.NoError(collect, err)
				assert.False(collect, found)
			}, 3*time.Second, 10*time.Millisecond, "the running snapshot must learn of the revocation")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := newCargoEnv(t)
			vessel := env.createVessel(t, `{"name":"Blocked cancellation","capacity_tonnes":10}`)
			path := env.book(t, env.operatorA, vessel["id"], "7")
			tag := `"1"`
			var tx pgx.Tx
			relation, mode := "vessels", "RowShareLock"
			if tt.duringSave {
				// Changing updated_by back to the operator makes the cancellation check its reference.
				edit := env.do(http.MethodPatch, path, env.admin, `{"description":"Revised manifest"}`, tag)
				require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())
				tag = edit.Header().Get("ETag")
				tx = env.holdClient(t, env.clientA)
				relation, mode = "cargoes", "RowExclusiveLock"
			} else {
				tx = env.holdVessel(t, vessel["id"])
			}
			id := uuid.MustParse(strings.TrimPrefix(path, cargoPath+"/"))
			store := repository.NewCargoRepository(env.observer)
			owner := entity.Principal{ID: env.clientA, Role: entity.RoleOperator}
			before, err := store.Get(t.Context(), owner, id)
			require.NoError(t, err)

			reply := startLockedRequest(t, tx, func() *httptest.ResponseRecorder {
				return env.do(http.MethodPost, path+"/cancel", env.operatorA, "", tag)
			})
			env.waitForLocks(t, relation, mode, 1)
			tt.invalidate(t, env)
			require.NoError(t, tx.Commit(t.Context()))

			cargoProblem(t, <-reply, http.StatusUnauthorized, "auth.unauthenticated")
			after, err := store.Get(t.Context(), owner, id)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			env.load(t, vessel["id"], "7.000")
		})
	}
}

func TestCargoBookingRollsBackWhenTheKeyExpiresDuringInsert(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Blocked insert","capacity_tonnes":10}`)
	tx := env.holdClient(t, env.clientA)
	reply := startLockedRequest(t, tx, func() *httptest.ResponseRecorder {
		return env.do(http.MethodPost, cargoPath, env.operatorA, cargoRequest(vessel["id"], "7"))
	})
	env.waitForLocks(t, "cargoes", "RowExclusiveLock", 1)
	env.clock.Store(&env.operatorAExpiry)
	require.NoError(t, tx.Commit(t.Context()))

	rec := <-reply
	cargoProblem(t, rec, http.StatusUnauthorized, "auth.unauthenticated")
	assert.Empty(t, rec.Header().Get("Location"))
	owner := entity.Principal{ID: env.clientA, Role: entity.RoleOperator}
	bookings, err := repository.NewCargoRepository(env.observer).List(t.Context(), owner, database.CargoQuery{Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, bookings)
	env.load(t, vessel["id"], "0.000")
}

func TestCargoBookingLocksSwappedEndpointsInTheSameOrderAndSeesDeactivation(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Facility deactivation","capacity_tonnes":10}`)
	env.createWarehouseOfA(t)
	require.Equal(t, http.StatusCreated, env.do(http.MethodPost, "/api/v1/facilities", env.fleetAdmin,
		warehouseBody("ACME-WH02", "Acme Warehouse 2", env.clientA)).Code)

	var otherFacilityLocked [2]bool
	for i, endpoints := range [][2]string{{"ACME-WH01", "ACME-WH02"}, {"ACME-WH02", "ACME-WH01"}} {
		tx, err := env.observer.Begin(t.Context())
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		_, err = tx.Exec(t.Context(), `
			UPDATE facilities SET deactivated_at = now(), deactivated_by = $1, version = version + 1
			WHERE code = 'ACME-WH01'`, env.adminID)
		require.NoError(t, err)

		body := fmt.Sprintf(`{"description":"Grain","weight_tonnes":7,"vessel_id":%q,"origin":{"facility_code":%q},"destination":{"facility_code":%q}}`,
			vessel["id"], endpoints[0], endpoints[1])
		reply := startLockedRequest(t, tx, func() *httptest.ResponseRecorder {
			return env.do(http.MethodPost, cargoPath, env.operatorA, body)
		})
		env.waitForLocks(t, "facilities", "RowShareLock", 1)
		_, err = env.observer.Exec(t.Context(), `
			SELECT code FROM facilities WHERE code = 'ACME-WH02' FOR NO KEY UPDATE NOWAIT`)
		otherFacilityLocked[i] = errors.Is(database.TranslateError(err), database.ErrLockTimeout)
		if !otherFacilityLocked[i] {
			require.NoError(t, err, "probe ACME-WH02 while the booking waits on ACME-WH01")
		}

		require.NoError(t, tx.Commit(t.Context()))
		cargoProblem(t, <-reply, http.StatusUnprocessableEntity, "location.facility_inactive")
		env.load(t, vessel["id"], "0.000")
		assert.Empty(t, env.cargo(t, cargoPath, env.operatorA)["data"])
		_, err = env.observer.Exec(t.Context(), `
			UPDATE facilities SET deactivated_at = NULL, deactivated_by = NULL, version = version + 1
			WHERE code = 'ACME-WH01'`)
		require.NoError(t, err)
	}
	assert.Equal(t, otherFacilityLocked[0], otherFacilityLocked[1],
		"swapping origin and destination must preserve whether ACME-WH02 is locked before ACME-WH01")
}

func TestCargoEditKeepsBothFacilitySnapshotsStableThroughCommit(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Facility coordinates","capacity_tonnes":10}`)
	env.createWarehouseOfA(t)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	tx := env.holdVessel(t, vessel["id"])
	var requests sync.WaitGroup
	defer func() {
		_ = tx.Rollback(t.Context())
		requests.Wait()
	}()

	edited := make(chan *httptest.ResponseRecorder, 1)
	requests.Go(func() {
		edited <- env.do(http.MethodPatch, path, env.operatorA,
			`{"weight_tonnes":2,"origin":{"facility_code":"ACME-WH01"},"destination":{"facility_code":"ACME-WH01"}}`, `"1"`)
	})
	env.waitForLocks(t, "vessels", "RowShareLock", 1)

	facility := make(chan *httptest.ResponseRecorder, 1)
	requests.Go(func() {
		facility <- env.do(http.MethodPatch, "/api/v1/facilities/ACME-WH01", env.fleetAdmin,
			`{"latitude":52,"longitude":5}`, `"1"`)
	})
	env.waitForLocks(t, "facilities", "RowExclusiveLock", 1)
	require.NoError(t, tx.Commit(t.Context()))

	edit, update := <-edited, <-facility
	require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())
	require.Equal(t, http.StatusOK, update.Code, update.Body.String())
	assert.Equal(t, 52.0, decodeBody(t, update)["latitude"])
	persisted := env.cargo(t, path, env.operatorA)
	assert.Equal(t, decodeBody(t, edit), persisted)
	assert.Equal(t, `"2"`, edit.Header().Get("ETag"))
	snapshot := map[string]any{"latitude": 51.9, "longitude": 4.1, "facility_code": "ACME-WH01"}
	assert.Equal(t, snapshot, persisted["origin"])
	assert.Equal(t, snapshot, persisted["destination"])
	env.load(t, vessel["id"], "2.000")
}

func TestCargoConditionalEditAndCancelHaveOneWinner(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Conditional","capacity_tonnes":10}`)
	path := env.book(t, env.operatorA, vessel["id"], "7")
	before := env.cargo(t, path, env.operatorA)
	for _, tt := range []struct{ method, suffix, body string }{
		{http.MethodPatch, "", `{"description":"New manifest"}`},
		{http.MethodPost, "/cancel", ""},
	} {
		cargoProblem(t, env.do(tt.method, path+tt.suffix, env.operatorA, tt.body), http.StatusPreconditionRequired, "precondition.required")
		cargoProblem(t, env.do(tt.method, path+tt.suffix, env.operatorA, tt.body, `"2"`), http.StatusPreconditionFailed, "precondition.failed")
		for _, alias := range []string{`"01"`, `"+1"`} {
			rejected := env.do(tt.method, path+tt.suffix, env.operatorA, tt.body, alias)
			cargoProblem(t, rejected, http.StatusPreconditionFailed, "precondition.failed")
			assert.Equal(t, before, env.cargo(t, path, env.operatorA), "%s %s", tt.method, alias)
			env.load(t, vessel["id"], "7.000")
		}
	}
	edit, stop := raceCargoRequests(func() *httptest.ResponseRecorder {
		return env.do(http.MethodPatch, path, env.admin, `{"description":"New manifest"}`, `"1"`)
	}, func() *httptest.ResponseRecorder {
		return env.do(http.MethodPost, path+"/cancel", env.operatorA, "", `"1"`)
	})
	winner, loser := edit, stop
	wantActor, wantStatus, wantDescription := env.adminID, "pending", "New manifest"
	if stop.Code == http.StatusOK {
		winner, loser = stop, edit
		wantActor, wantStatus, wantDescription = env.clientA, "cancelled", "Grain"
	}
	require.Equal(t, http.StatusOK, winner.Code, winner.Body.String())
	cargoProblem(t, loser, http.StatusPreconditionFailed, "precondition.failed")
	assert.Equal(t, `"2"`, winner.Header().Get("ETag"))
	persisted := env.cargo(t, path, env.operatorA)
	assert.Equal(t, decodeBody(t, winner), persisted)
	assert.Equal(t, wantActor.String(), persisted["updated_by"])
	assert.Equal(t, wantStatus, persisted["status"])
	assert.Equal(t, wantDescription, persisted["description"])
}

func TestCargoWriteResponsesWaitForCommit(t *testing.T) {
	env := newCargoEnv(t)
	source := env.createVessel(t, `{"name":"Source","capacity_tonnes":10}`)
	target := env.createVessel(t, `{"name":"Target","capacity_tonnes":10}`)
	path := env.book(t, env.operatorA, source["id"], "6")
	observedStore := repository.NewCargoRepository(env.observer)
	actor := entity.Principal{ID: env.clientA, Role: entity.RoleOperator}
	query := database.CargoQuery{Limit: 10}
	before, err := observedStore.List(t.Context(), actor, query)
	require.NoError(t, err)
	require.Len(t, before, 1)
	_, err = env.pool.Exec(t.Context(), `
		CREATE FUNCTION reject_cargo_commit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'test rejected the cargo commit';
		END;
		$$;
		CREATE CONSTRAINT TRIGGER reject_cargo_commit AFTER INSERT OR UPDATE ON cargoes
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_cargo_commit();
	`)
	require.NoError(t, err)
	for _, tt := range []struct{ name, method, path, body string }{
		{"book", http.MethodPost, cargoPath, cargoRequest(target["id"], "4")},
		{"edit", http.MethodPatch, path, fmt.Sprintf(`{"vessel_id":%q,"weight_tonnes":4}`, target["id"])},
		{"cancel", http.MethodPost, path + "/cancel", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := env.do(tt.method, tt.path, env.operatorA, tt.body, `"1"`)
			require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			assert.Empty(t, rec.Header().Get("ETag"))
			assert.Empty(t, rec.Header().Get("Location"))
			env.load(t, source["id"], "6.000")
			env.load(t, target["id"], "0.000")
			persisted, err := observedStore.List(t.Context(), actor, query)
			require.NoError(t, err)
			assert.Equal(t, before, persisted)
		})
	}
}

func TestCargoClaimsUseExactActiveLoadAcrossOwners(t *testing.T) {
	env := newCargoEnv(t)
	target := env.createVessel(t, `{"name":"Target","capacity_tonnes":10}`)
	source := env.createVessel(t, `{"name":"Source","capacity_tonnes":10}`)
	closed := env.book(t, env.operatorB, target["id"], "8")
	env.setStatus(t, closed, entity.CargoStatusDelivered)
	active := env.book(t, env.operatorB, target["id"], "3.333")
	env.setStatus(t, active, entity.CargoStatusInTransit)
	env.book(t, env.operatorA, target["id"], "2.667")

	path := env.book(t, env.operatorB, target["id"], "3.999")
	env.load(t, target["id"], "9.999")
	last := env.book(t, env.operatorA, target["id"], "0.001")
	env.load(t, target["id"], "10.000")
	cargoProblem(t, env.do(http.MethodPost, cargoPath, env.operatorA, cargoRequest(target["id"], "0.001")),
		http.StatusUnprocessableEntity, "vessel.over_capacity")
	env.load(t, target["id"], "10.000")
	require.Equal(t, http.StatusOK, env.do(http.MethodPost, last+"/cancel", env.operatorA, "", `"1"`).Code)

	smaller := env.do(http.MethodPatch, path, env.operatorB, `{"weight_tonnes":3.998}`, `"1"`)
	require.Equal(t, http.StatusOK, smaller.Code, smaller.Body.String())
	below := env.do(http.MethodPatch, path, env.operatorB, `{"weight_tonnes":3.999}`, `"2"`)
	require.Equal(t, http.StatusOK, below.Code, below.Body.String())
	env.load(t, target["id"], "9.999")
	exact := env.do(http.MethodPatch, path, env.operatorB, `{"weight_tonnes":4}`, `"3"`)
	require.Equal(t, http.StatusOK, exact.Code, exact.Body.String())
	cargoProblem(t, env.do(http.MethodPatch, path, env.operatorB, `{"weight_tonnes":4.001}`, `"4"`),
		http.StatusUnprocessableEntity, "vessel.over_capacity")
	assert.Equal(t, decodeBody(t, exact), env.cargo(t, path, env.operatorB))
	env.load(t, target["id"], "10.000")
	require.Equal(t, http.StatusOK, env.do(http.MethodPost, path+"/cancel", env.operatorB, "", `"4"`).Code)

	transfer := env.book(t, env.operatorA, source["id"], "5")
	for _, tt := range []struct{ weight, load, version string }{
		{"3.999", "9.999", `"1"`},
		{"4", "10.000", `"3"`},
	} {
		move := env.do(http.MethodPatch, transfer, env.operatorA,
			fmt.Sprintf(`{"vessel_id":%q,"weight_tonnes":%s}`, target["id"], tt.weight), tt.version)
		require.Equal(t, http.StatusOK, move.Code, move.Body.String())
		assert.Equal(t, target["id"], decodeBody(t, move)["vessel_id"])
		env.load(t, target["id"], tt.load)
		env.load(t, source["id"], "0.000")
		back := env.do(http.MethodPatch, transfer, env.operatorA, fmt.Sprintf(`{"vessel_id":%q}`, source["id"]), move.Header().Get("ETag"))
		require.Equal(t, http.StatusOK, back.Code, back.Body.String())
	}
	before := env.cargo(t, transfer, env.operatorA)
	over := env.do(http.MethodPatch, transfer, env.operatorA, fmt.Sprintf(`{"vessel_id":%q,"weight_tonnes":4.001}`, target["id"]), `"5"`)
	cargoProblem(t, over, http.StatusUnprocessableEntity, "vessel.over_capacity")
	assert.Equal(t, before, env.cargo(t, transfer, env.operatorA))
	env.load(t, source["id"], "4.000")
	env.load(t, target["id"], "6.000")
}

func TestCargoCompetingBookingsCommitOnlyOneClaim(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Concurrent bookings","capacity_tonnes":10}`)
	body := cargoRequest(vessel["id"], "6")
	first, second := env.raceVesselWrites(t, vessel["id"], true, func() *httptest.ResponseRecorder {
		return env.do(http.MethodPost, cargoPath, env.operatorA, body)
	}, func() *httptest.ResponseRecorder {
		return env.do(http.MethodPost, cargoPath, env.operatorB, body)
	})
	if second.Code == http.StatusCreated {
		first, second = second, first
	}
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	cargoProblem(t, second, http.StatusUnprocessableEntity, "vessel.over_capacity")
	env.load(t, vessel["id"], "6.000")
	assert.Equal(t, []any{decodeBody(t, first)}, env.cargo(t, cargoPath, env.tracker)["data"])
}

func TestCargoBookingAndVesselDecreaseHaveOneFeasibleWinner(t *testing.T) {
	for _, tt := range []struct {
		name       string
		cargoFirst bool
	}{{"booking first", true}, {"decrease first", false}} {
		t.Run(tt.name, func(t *testing.T) {
			env := newCargoEnv(t)
			vessel := env.createVessel(t, `{"name":"Concurrent decrease","capacity_tonnes":10}`)
			path := vesselPath(vessel)
			book, decrease := env.raceVesselWrites(t, vessel["id"], tt.cargoFirst, func() *httptest.ResponseRecorder {
				return env.do(http.MethodPost, cargoPath, env.operatorA, cargoRequest(vessel["id"], "6"))
			}, func() *httptest.ResponseRecorder {
				return env.do(http.MethodPatch, path, env.fleetAdmin, `{"capacity_tonnes":5}`, `"1"`)
			})
			if tt.cargoFirst {
				require.Equal(t, http.StatusCreated, book.Code, book.Body.String())
				cargoProblem(t, decrease, http.StatusUnprocessableEntity, "vessel.capacity_below_load")
				assert.Equal(t, vessel, env.cargo(t, path, env.fleetAdmin))
				assert.Equal(t, decodeBody(t, book), env.cargo(t, book.Header().Get("Location"), env.operatorA))
				env.load(t, vessel["id"], "6.000")
				return
			}
			cargoProblem(t, book, http.StatusUnprocessableEntity, "vessel.over_capacity")
			require.Equal(t, http.StatusOK, decrease.Code, decrease.Body.String())
			persisted := env.cargo(t, path, env.fleetAdmin)
			assert.Equal(t, float64(5), persisted["capacity_tonnes"])
			assert.Equal(t, float64(2), persisted["version"])
			env.load(t, vessel["id"], "0.000")
		})
	}
}

func TestCargoTransferAndVesselRetirementHaveOneFeasibleWinner(t *testing.T) {
	for _, tt := range []struct {
		name       string
		cargoFirst bool
	}{{"transfer first", true}, {"retirement first", false}} {
		t.Run(tt.name, func(t *testing.T) {
			env := newCargoEnv(t)
			source := env.createVessel(t, `{"name":"Source","capacity_tonnes":10}`)
			target := env.createVessel(t, `{"name":"Target","capacity_tonnes":10}`)
			path := env.book(t, env.operatorA, source["id"], "6")
			before := env.cargo(t, path, env.operatorA)
			transfer, retire := env.raceVesselWrites(t, target["id"], tt.cargoFirst, func() *httptest.ResponseRecorder {
				return env.do(http.MethodPatch, path, env.operatorA, fmt.Sprintf(`{"vessel_id":%q}`, target["id"]), `"1"`)
			}, func() *httptest.ResponseRecorder {
				return env.do(http.MethodDelete, vesselPath(target), env.fleetAdmin, "", `"1"`)
			})
			if tt.cargoFirst {
				cargoProblem(t, retire, http.StatusConflict, "vessel.has_active_cargo")
				require.Equal(t, http.StatusOK, transfer.Code, transfer.Body.String())
				assert.Equal(t, target, env.cargo(t, vesselPath(target), env.fleetAdmin))
				persisted := env.cargo(t, path, env.operatorA)
				assert.Equal(t, decodeBody(t, transfer), persisted)
				assert.Equal(t, target["id"], persisted["vessel_id"])
				assert.Equal(t, `"2"`, transfer.Header().Get("ETag"))
				env.load(t, source["id"], "0.000")
				env.load(t, target["id"], "6.000")
				return
			}
			require.Equal(t, http.StatusNoContent, retire.Code, retire.Body.String())
			cargoProblem(t, transfer, http.StatusUnprocessableEntity, "vessel.deleted")
			assert.Equal(t, before, env.cargo(t, path, env.operatorA))
			assert.NotNil(t, env.cargo(t, vesselPath(target), env.fleetAdmin)["deleted_at"])
			env.load(t, source["id"], "6.000")
			env.load(t, target["id"], "0.000")
		})
	}
}

func TestCargoOppositeTransfersBothCommit(t *testing.T) {
	env := newCargoEnv(t)
	a := env.createVessel(t, `{"name":"First","capacity_tonnes":10}`)
	b := env.createVessel(t, `{"name":"Second","capacity_tonnes":10}`)
	lowerID, higherID := a["id"].(string), b["id"].(string)
	if lowerID > higherID {
		lowerID, higherID = higherID, lowerID
	}
	pathA := env.book(t, env.operatorA, lowerID, "4")
	pathB := env.book(t, env.operatorB, higherID, "5")
	// Queue the transfer from the lower ID first. If the opposite transfer
	// locks its source before waiting, it will already hold the higher ID.
	first, second := env.raceVesselWrites(t, lowerID, true, func() *httptest.ResponseRecorder {
		return env.do(http.MethodPatch, pathA, env.operatorA, fmt.Sprintf(`{"vessel_id":%q}`, higherID), `"1"`)
	}, func() *httptest.ResponseRecorder {
		return env.do(http.MethodPatch, pathB, env.operatorB, fmt.Sprintf(`{"vessel_id":%q}`, lowerID), `"1"`)
	})
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	assert.Equal(t, `"2"`, first.Header().Get("ETag"))
	assert.Equal(t, `"2"`, second.Header().Get("ETag"))
	assert.Equal(t, higherID, env.cargo(t, pathA, env.operatorA)["vessel_id"])
	assert.Equal(t, lowerID, env.cargo(t, pathB, env.operatorB)["vessel_id"])
	env.load(t, lowerID, "5.000")
	env.load(t, higherID, "4.000")
}
