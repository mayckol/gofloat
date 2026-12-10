package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
)

// Keys in the shape of real ones; each names its role, so a test can see which one the API got.
var testKeys = map[entity.Role]string{
	entity.RoleViewer:     "gf_test_viewerKey001_" + strings.Repeat("v", 49),
	entity.RoleOperator:   "gf_test_operatorKey1_" + strings.Repeat("o", 49),
	entity.RoleTracker:    "gf_test_trackerKey01_" + strings.Repeat("t", 49),
	entity.RoleFleetAdmin: "gf_test_fleetKey0001_" + strings.Repeat("f", 49),
	entity.RoleAdmin:      "gf_test_adminKey0001_" + strings.Repeat("a", 49),
}

const (
	vesselID = "019af0d0-0000-7000-8000-000000000203"
	cargoID  = "019af0d0-0000-7000-8000-000000000302"
)

// Answers of the fake API: an internal and a customer view of the same vessel, as the API gives them.
const (
	internalVessel = `{"id":"` + vesselID + `","name":"Demo Cygnus","capacity_tonnes":8000,"location":{"latitude":47.123456,"longitude":-31.654321,"facility_code":null},"version":3}`
	customerVessel = `{"id":"` + vesselID + `","name":"Demo Cygnus","capacity_tonnes":8000,"location":{"facility_code":null},"version":3}`
	facilityList   = `{"data":[{"code":"NLRTM","name":"Rotterdam","kind":"seaport","latitude":51.95,"longitude":4.14,"owner_client_id":null,"active":true,"version":1}],"next_cursor":null}`
	cargoAnswer    = `{"id":"` + cargoID + `","description":"Coffee","weight_tonnes":120,"status":"in_transit","vessel_id":"` + vesselID + `",` +
		`"origin":{"latitude":40.66,"longitude":-74.04,"facility_code":"USNYC"},"destination":{"latitude":51.95,"longitude":4.14,"facility_code":"NLRTM"},"version":2}`
)

type recorded struct {
	method, path, key, ifMatch, idempotencyKey string
	body                                       map[string]any
}

// fakeAPI answers like the gofloat API: the customer view for viewer and operator keys, and
// whatever a test sets in answers for a method and path.
type fakeAPI struct {
	*httptest.Server
	mu       sync.Mutex
	requests []recorded
	answers  map[string]func(w http.ResponseWriter, r *http.Request)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	f := &fakeAPI{answers: map[string]func(http.ResponseWriter, *http.Request){}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := recorded{method: r.Method, path: r.URL.Path, key: r.Header.Get("X-API-Key"),
			ifMatch: r.Header.Get("If-Match"), idempotencyKey: r.Header.Get("Idempotency-Key")}
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			_ = json.Unmarshal(raw, &rec.body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, rec)
		answer := f.answers[r.Method+" "+r.URL.Path]
		f.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		f.defaultAnswer(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAPI) defaultAnswer(w http.ResponseWriter, r *http.Request) {
	customer := r.Header.Get("X-API-Key") == testKeys[entity.RoleViewer] || r.Header.Get("X-API-Key") == testKeys[entity.RoleOperator]
	vessel := internalVessel
	if customer {
		vessel = customerVessel
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/v1/vessels":
		_, _ = io.WriteString(w, `{"data":[`+vessel+`],"next_cursor":null}`)
	case "/api/v1/vessels/" + vesselID:
		_, _ = io.WriteString(w, vessel)
	case "/api/v1/facilities":
		_, _ = io.WriteString(w, facilityList)
	case "/api/v1/cargoes":
		_, _ = io.WriteString(w, `{"data":[`+cargoAnswer+`],"next_cursor":null}`)
	case "/api/v1/cargoes/" + cargoID:
		_, _ = io.WriteString(w, cargoAnswer)
	case "/api/v1/cargoes/" + cargoID + "/tracking":
		_, _ = io.WriteString(w, `{"data":[{"id":"019af0d0-0000-7000-8000-000000000401","source":"manual","location":{"facility_code":"USNYC"},"note":"Sealed","recorded_at":"2026-11-01T10:00:00Z","vessel_id":"`+vesselID+`"}],"next_cursor":null}`)
	default:
		writeProblem(w, http.StatusNotFound, "Not Found", "not_found", "")
	}
}

func writeProblem(w http.ResponseWriter, status int, title, code, extra string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `{"type":"about:blank","title":"`+title+`","status":`+strconv.Itoa(status)+`,"detail":"internal detail text","code":"`+code+`","request_id":"r1"`+extra+`}`)
}

func (f *fakeAPI) last(method, path string) recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if f.requests[i].method == method && f.requests[i].path == path {
			return f.requests[i]
		}
	}
	return recorded{}
}

// newTestDemo serves the demo's routes against api, with marine for sea conditions.
func newTestDemo(t *testing.T, api *fakeAPI, marineURL string) http.Handler {
	t.Helper()
	app, err := newDemo(&apiClient{baseURL: api.URL, keys: testKeys, http: api.Client()}, newMarine(marineURL, http.DefaultClient))
	require.NoError(t, err)
	return app.routes()
}

// send makes a request to the demo as role, from htmx unless form is nil for a GET.
func send(t *testing.T, h http.Handler, role entity.Role, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: roleCookie, Value: string(role)})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertNoKey(t *testing.T, body string) {
	t.Helper()
	for role, key := range testKeys {
		assert.NotContains(t, body, key, "the %s key reached the page", role)
		assert.NotContains(t, body, key[:20], "the key_id of the %s key reached the page", role)
	}
}

func TestEveryRoleCallsTheAPIWithItsOwnKeyAndTheKeyNeverReachesThePage(t *testing.T) {
	api := newFakeAPI(t)
	h := newTestDemo(t, api, "http://127.0.0.1:1")
	for role, key := range testKeys {
		t.Run(string(role), func(t *testing.T) {
			for _, path := range []string{"/demo/", "/demo/vessels", "/demo/cargoes", "/demo/facilities", "/demo/vessels/" + vesselID, "/demo/cargoes/" + cargoID} {
				rec := send(t, h, role, http.MethodGet, path, nil)

				require.Equal(t, http.StatusOK, rec.Code, path)
				assertNoKey(t, rec.Body.String())
			}
			assert.Equal(t, key, api.last(http.MethodGet, "/api/v1/cargoes/"+cargoID).key)
		})
	}
}

func TestWithoutARoleCookieThePageCallsTheAPIAsViewer(t *testing.T) {
	api := newFakeAPI(t)
	h := newTestDemo(t, api, "http://127.0.0.1:1")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/demo/vessels", nil)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, testKeys[entity.RoleViewer], api.last(http.MethodGet, "/api/v1/vessels").key)
}

func TestSwitchRoleSetsOnlyTheRoleNameAndTellsThePanelsToReload(t *testing.T) {
	h := newTestDemo(t, newFakeAPI(t), "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleViewer, http.MethodPost, "/demo/role", url.Values{"role": {"tracker"}})

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "role-changed", rec.Header().Get("HX-Trigger"))
	cookie := rec.Result().Cookies()[0]
	assert.Equal(t, "tracker", cookie.Value)
	assert.Equal(t, http.SameSiteStrictMode, cookie.SameSite)
	assert.True(t, cookie.HttpOnly)
	assert.Contains(t, rec.Body.String(), "Tracker")
	assertNoKey(t, rec.Body.String())

	rec = send(t, h, entity.RoleViewer, http.MethodPost, "/demo/role", url.Values{"role": {"root"}})
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
}

func TestACustomerRoleSeesNoVesselCoordinates(t *testing.T) {
	h := newTestDemo(t, newFakeAPI(t), "http://127.0.0.1:1")

	customer := send(t, h, entity.RoleOperator, http.MethodGet, "/demo/vessels", nil).Body.String()
	internal := send(t, h, entity.RoleTracker, http.MethodGet, "/demo/vessels", nil).Body.String()

	assert.Contains(t, customer, "at sea or at a facility this role may not see", "facility_code null is either (Q34)")
	assert.NotContains(t, customer, "47.12")
	assert.NotContains(t, customer, "&#34;lat&#34;", "the map data of a customer has no coordinates")
	assert.Contains(t, internal, "47.123456, -31.654321", "the coordinates as the API gives them, not rounded")
	assert.Contains(t, internal, "&#34;lat&#34;:47.123456")
}

func TestSeaConditionsComeFromTheMarineAPIOrFallBack(t *testing.T) {
	var calls int
	var mu sync.Mutex
	marineAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		assert.Equal(t, "/v1/marine", r.URL.Path)
		assert.Equal(t, "47.12", r.URL.Query().Get("latitude"))
		assert.Equal(t, "-31.65", r.URL.Query().Get("longitude"))
		_, _ = io.WriteString(w, `{"current":{"time":"2026-12-10T11:45","wave_height":2.2,"wave_direction":237}}`)
	}))
	t.Cleanup(marineAPI.Close)
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(failing.Close)
	path := "/demo/vessels/" + vesselID + "/sea"

	t.Run("internal role at sea", func(t *testing.T) {
		h := newTestDemo(t, newFakeAPI(t), marineAPI.URL)

		first := send(t, h, entity.RoleTracker, http.MethodGet, path, nil).Body.String()
		second := send(t, h, entity.RoleTracker, http.MethodGet, path, nil).Body.String()

		assert.Contains(t, first, "2.2 m waves")
		assert.Contains(t, first, "from 237°")
		assert.Equal(t, first, second)
		assert.Equal(t, 1, calls, "the second read comes from the cache")
	})
	t.Run("marine API fails", func(t *testing.T) {
		h := newTestDemo(t, newFakeAPI(t), failing.URL)

		body := send(t, h, entity.RoleTracker, http.MethodGet, path, nil).Body.String()

		assert.Contains(t, body, "Sea conditions are unavailable right now.")
	})
	t.Run("customer role with the position hidden", func(t *testing.T) {
		h := newTestDemo(t, newFakeAPI(t), failing.URL)

		body := send(t, h, entity.RoleOperator, http.MethodGet, path, nil).Body.String()

		assert.Contains(t, body, "this role does not see where the vessel is")
	})
}

func TestActionsARoleLacksAreNotRendered(t *testing.T) {
	h := newTestDemo(t, newFakeAPI(t), "http://127.0.0.1:1")
	tests := []struct {
		role       entity.Role
		path       string
		present    []string
		notPresent []string
	}{
		{entity.RoleViewer, "/demo/vessels/" + vesselID, nil, []string{"/location\"", "/edit\"", "/delete\""}},
		{entity.RoleTracker, "/demo/vessels/" + vesselID, []string{"/location\""}, []string{"/edit\"", "/delete\""}},
		{entity.RoleFleetAdmin, "/demo/vessels/" + vesselID, []string{"/location\"", "/edit\"", "/delete\""}, nil},
		{entity.RoleViewer, "/demo/cargoes/" + cargoID, nil, []string{"/status\"", "/tracking\"", "/edit\"", "Correct this entry"}},
		{entity.RoleOperator, "/demo/cargoes/" + cargoID, []string{"Move to delivered", "/tracking\"", "/edit\"", "Correct this entry"}, []string{"name=\"visibility\""}},
		{entity.RoleFleetAdmin, "/demo/cargoes/" + cargoID, nil, []string{"/status\"", "/tracking\"", "/edit\""}},
		{entity.RoleViewer, "/demo/cargoes", nil, []string{"Book cargo"}},
		{entity.RoleOperator, "/demo/cargoes", []string{"Book cargo"}, nil},
		{entity.RoleTracker, "/demo/facilities", nil, []string{"Add facility"}},
		{entity.RoleFleetAdmin, "/demo/facilities", []string{"Add facility"}, nil},
	}
	for _, tt := range tests {
		t.Run(string(tt.role)+" "+tt.path, func(t *testing.T) {
			body := send(t, h, tt.role, http.MethodGet, tt.path, nil).Body.String()

			for _, s := range tt.present {
				assert.Contains(t, body, s)
			}
			for _, s := range tt.notPresent {
				assert.NotContains(t, body, s)
			}
		})
	}
}

func TestBookingACargoSendsTheIdempotencyKeyAndShowsTheNewCargo(t *testing.T) {
	api := newFakeAPI(t)
	api.answers["POST /api/v1/cargoes"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, cargoAnswer)
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleOperator, http.MethodPost, "/demo/cargoes", url.Values{
		"idempotency_key": {"key-1"}, "description": {"Coffee"}, "weight_tonnes": {"120.5"}, "vessel_id": {vesselID},
		"origin_facility_code": {"USNYC"}, "destination_facility_code": {"NLRTM"},
	})

	require.Equal(t, http.StatusOK, rec.Code)
	got := api.last(http.MethodPost, "/api/v1/cargoes")
	assert.Equal(t, testKeys[entity.RoleOperator], got.key)
	assert.Equal(t, "key-1", got.idempotencyKey)
	assert.Equal(t, map[string]any{
		"description": "Coffee", "weight_tonnes": 120.5, "vessel_id": vesselID,
		"origin": map[string]any{"facility_code": "USNYC"}, "destination": map[string]any{"facility_code": "NLRTM"},
	}, got.body)
	assert.Equal(t, "#detail", rec.Header().Get("HX-Retarget"))
	assert.Equal(t, "data-changed", rec.Header().Get("HX-Trigger"))
	assert.Contains(t, rec.Body.String(), "Cargo booked")
}

func TestAWrongNumberGoesToTheAPIAsTextSoItsValidationAnswers(t *testing.T) {
	api := newFakeAPI(t)
	api.answers["PATCH /api/v1/vessels/"+vesselID] = func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusUnprocessableEntity, "Unprocessable Entity", "validation.failed",
			`,"errors":[{"field":"capacity_tonnes","message":"must be a number"}]`)
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleFleetAdmin, http.MethodPost, "/demo/vessels/"+vesselID+"/edit", url.Values{
		"version": {"3"}, "name": {"Cygnus"}, "capacity_tonnes": {"lots"},
	})

	assert.Equal(t, map[string]any{"name": "Cygnus", "capacity_tonnes": "lots"}, api.last(http.MethodPatch, "/api/v1/vessels/"+vesselID).body)
	body := rec.Body.String()
	assert.Contains(t, body, "validation.failed")
	assert.Contains(t, body, "<code>capacity_tonnes</code> must be a number")
	assert.Empty(t, rec.Header().Get("HX-Retarget"), "an error stays next to the form")
}

func TestAStaleVersionShowsThe412NextToTheForm(t *testing.T) {
	api := newFakeAPI(t)
	api.answers["PUT /api/v1/vessels/"+vesselID+"/location"] = func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusPreconditionFailed, "Precondition Failed", "precondition.failed", "")
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleTracker, http.MethodPost, "/demo/vessels/"+vesselID+"/location", url.Values{
		"version": {"2"}, "location_latitude": {"48.5"}, "location_longitude": {"-30"}, "location_facility_code": {""},
	})

	require.Equal(t, http.StatusOK, rec.Code)
	got := api.last(http.MethodPut, "/api/v1/vessels/"+vesselID+"/location")
	assert.Equal(t, `"2"`, got.ifMatch)
	assert.Equal(t, map[string]any{"location": map[string]any{"latitude": 48.5, "longitude": -30.0}}, got.body)
	body := rec.Body.String()
	assert.Contains(t, body, "412 Precondition Failed")
	assert.Contains(t, body, "<code>precondition.failed</code>")
	assert.NotContains(t, body, "internal detail text", "only the title, code and field errors of a problem are shown")
	assert.Empty(t, rec.Header().Get("HX-Retarget"))
}

func TestAForbiddenActionShowsTheAPIs403(t *testing.T) {
	api := newFakeAPI(t)
	api.answers["DELETE /api/v1/vessels/"+vesselID] = func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "auth.forbidden", "")
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleViewer, http.MethodPost, "/demo/vessels/"+vesselID+"/delete", url.Values{"version": {"3"}})

	assert.Equal(t, testKeys[entity.RoleViewer], api.last(http.MethodDelete, "/api/v1/vessels/"+vesselID).key)
	assert.Equal(t, `"3"`, api.last(http.MethodDelete, "/api/v1/vessels/"+vesselID).ifMatch)
	assert.Contains(t, rec.Body.String(), "403 Forbidden")
	assert.Contains(t, rec.Body.String(), "auth.forbidden")
}

func TestCargoActionsSendTheirVersionAndBody(t *testing.T) {
	api := newFakeAPI(t)
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, cargoAnswer) }
	api.answers["PATCH /api/v1/cargoes/"+cargoID+"/status"] = ok
	api.answers["POST /api/v1/cargoes/"+cargoID+"/cancel"] = ok
	api.answers["PATCH /api/v1/cargoes/"+cargoID] = ok
	api.answers["POST /api/v1/cargoes/"+cargoID+"/tracking"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")
	base := "/demo/cargoes/" + cargoID

	rec := send(t, h, entity.RoleTracker, http.MethodPost, base+"/status", url.Values{"version": {"2"}, "status": {"delivered"}})
	got := api.last(http.MethodPatch, "/api/v1/cargoes/"+cargoID+"/status")
	assert.Equal(t, `"2"`, got.ifMatch)
	assert.Equal(t, map[string]any{"status": "delivered"}, got.body)
	assert.Contains(t, rec.Body.String(), "Status changed to delivered.")

	send(t, h, entity.RoleOperator, http.MethodPost, base+"/cancel", url.Values{"version": {"1"}})
	got = api.last(http.MethodPost, "/api/v1/cargoes/"+cargoID+"/cancel")
	assert.Equal(t, `"1"`, got.ifMatch)
	assert.Nil(t, got.body)

	send(t, h, entity.RoleOperator, http.MethodPost, base+"/edit", url.Values{"version": {"2"}, "description": {"Tea"}, "weight_tonnes": {""}})
	got = api.last(http.MethodPatch, "/api/v1/cargoes/"+cargoID)
	assert.Equal(t, `"2"`, got.ifMatch)
	assert.Equal(t, map[string]any{"description": "Tea"}, got.body)

	rec = send(t, h, entity.RoleTracker, http.MethodPost, base+"/tracking", url.Values{
		"idempotency_key": {"key-2"}, "corrects_id": {"019af0d0-0000-7000-8000-000000000401"}, "note": {"Wrong port"},
		"location_facility_code": {"NLRTM"},
	})
	got = api.last(http.MethodPost, "/api/v1/cargoes/"+cargoID+"/tracking")
	assert.Equal(t, "key-2", got.idempotencyKey)
	assert.Equal(t, map[string]any{
		"corrects_id": "019af0d0-0000-7000-8000-000000000401", "note": "Wrong port", "location": map[string]any{"facility_code": "NLRTM"},
	}, got.body)
	assert.Contains(t, rec.Body.String(), "Tracking entry corrected.")
}

func TestVesselAndFacilityActionsCallTheirRoutes(t *testing.T) {
	api := newFakeAPI(t)
	api.answers["POST /api/v1/vessels"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, internalVessel)
	}
	api.answers["POST /api/v1/facilities"] = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"code":"DEMO-HUB2","name":"Hub","kind":"depot","latitude":1,"longitude":2,"active":true,"version":1}`)
	}
	api.answers["GET /api/v1/facilities/DEMO-HUB2"] = api.answers["POST /api/v1/facilities"]
	api.answers["POST /api/v1/facilities/DEMO-HUB2/deactivate"] = api.answers["POST /api/v1/facilities"]
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleFleetAdmin, http.MethodPost, "/demo/vessels", url.Values{"name": {"Delphinus"}, "capacity_tonnes": {"5000"}, "location_facility_code": {"NLRTM"}})
	assert.Equal(t, map[string]any{"name": "Delphinus", "capacity_tonnes": 5000.0, "location": map[string]any{"facility_code": "NLRTM"}},
		api.last(http.MethodPost, "/api/v1/vessels").body)
	assert.Contains(t, rec.Body.String(), "Vessel registered.")

	rec = send(t, h, entity.RoleFleetAdmin, http.MethodPost, "/demo/facilities", url.Values{
		"code": {"DEMO-HUB2"}, "name": {"Hub"}, "kind": {"depot"}, "latitude": {"1"}, "longitude": {"2"}, "unlocode": {""},
	})
	assert.Equal(t, map[string]any{"code": "DEMO-HUB2", "name": "Hub", "kind": "depot", "latitude": 1.0, "longitude": 2.0},
		api.last(http.MethodPost, "/api/v1/facilities").body)
	assert.Contains(t, rec.Body.String(), "Facility added.")

	rec = send(t, h, entity.RoleFleetAdmin, http.MethodPost, "/demo/facilities/DEMO-HUB2/deactivate", url.Values{"version": {"1"}})
	assert.Equal(t, `"1"`, api.last(http.MethodPost, "/api/v1/facilities/DEMO-HUB2/deactivate").ifMatch)
	assert.Contains(t, rec.Body.String(), "Facility deactivated.")

	rec = send(t, h, entity.RoleFleetAdmin, http.MethodPost, "/demo/facilities/DEMO-HUB2/destroy", url.Values{"version": {"1"}})
	assert.Contains(t, rec.Body.String(), "demo.unknown_action")
}

func TestEveryRoleReadsTheDeactivatedFacilitiesItMaySee(t *testing.T) {
	api := newFakeAPI(t)
	var mu sync.Mutex
	queries := map[string]url.Values{}
	api.answers["GET /api/v1/facilities"] = func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries[r.Header.Get("X-API-Key")] = r.URL.Query()
		mu.Unlock()
		_, _ = io.WriteString(w, `{"data":[{"code":"DEMO-HUB2","name":"Hub","kind":"depot","latitude":43.3,"longitude":-8.4,"owner_client_id":null,"active":false,"version":2}],"next_cursor":null}`)
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")
	for role, key := range testKeys {
		t.Run(string(role), func(t *testing.T) {
			body := send(t, h, role, http.MethodGet, "/demo/facilities", nil).Body.String()

			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, "true", queries[key].Get("include_inactive"), "a vessel can still be at a deactivated facility")
			assert.Contains(t, body, "&#34;code&#34;:&#34;DEMO-HUB2&#34;", "the map can place what is at it")
			assert.Contains(t, body, `<span class="badge cancelled">inactive</span>`)
		})
	}
}

func TestAPendingCargoCanChangeItsOriginAndDestination(t *testing.T) {
	api := newFakeAPI(t)
	pending := strings.Replace(cargoAnswer, `"in_transit"`, `"pending"`, 1)
	api.answers["GET /api/v1/cargoes/"+cargoID] = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, pending) }
	api.answers["PATCH /api/v1/cargoes/"+cargoID] = api.answers["GET /api/v1/cargoes/"+cargoID]
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	body := send(t, h, entity.RoleOperator, http.MethodGet, "/demo/cargoes/"+cargoID, nil).Body.String()
	assert.Contains(t, body, `<select name="origin_facility_code"><option value="">Keep USNYC</option>`)
	assert.Contains(t, body, `<select name="destination_facility_code"><option value="">Keep NLRTM</option>`)

	send(t, h, entity.RoleOperator, http.MethodPost, "/demo/cargoes/"+cargoID+"/edit", url.Values{
		"version": {"2"}, "description": {"Coffee"}, "origin_facility_code": {""}, "destination_facility_code": {"NLRTM"},
	})
	assert.Equal(t, map[string]any{"description": "Coffee", "destination": map[string]any{"facility_code": "NLRTM"}},
		api.last(http.MethodPatch, "/api/v1/cargoes/"+cargoID).body, "a kept end is not sent")

	inTransit := send(t, newTestDemo(t, newFakeAPI(t), "http://127.0.0.1:1"), entity.RoleOperator, http.MethodGet, "/demo/cargoes/"+cargoID, nil).Body.String()
	assert.Contains(t, inTransit, "only the description may change")
	assert.NotContains(t, inTransit, `name="origin_facility_code"`, "in transit, the ends are final")
}

func TestAnActionNotSentByHtmxIsRefused(t *testing.T) {
	api := newFakeAPI(t)
	h := newTestDemo(t, api, "http://127.0.0.1:1")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/demo/vessels/"+vesselID+"/delete", strings.NewReader("version=3"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: roleCookie, Value: "admin"})
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, api.last(http.MethodDelete, "/api/v1/vessels/"+vesselID).method, "the API was never called")
}

func TestAnUnreachableAPIShowsAFriendlyProblem(t *testing.T) {
	api := newFakeAPI(t)
	api.Close()
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	rec := send(t, h, entity.RoleTracker, http.MethodGet, "/demo/vessels", nil)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "The API could not be reached")
	assert.NotContains(t, rec.Body.String(), "127.0.0.1")
}

func TestTheHistoryIsReadToItsLastPage(t *testing.T) {
	api := newFakeAPI(t)
	api.answers["GET /api/v1/cargoes/"+cargoID+"/tracking"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") == "" {
			_, _ = io.WriteString(w, `{"data":[],"next_cursor":"page-2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"x","source":"vessel_position","location":{"latitude":45.5,"longitude":-20.25,"facility_code":null},"recorded_at":"2026-11-02T10:00:00Z"},`+
			`{"id":"y","source":"manual","location":{"latitude":12.5,"longitude":12.5,"facility_code":null},"recorded_at":"2026-11-03T10:00:00Z","corrected_by":"z"}],"next_cursor":null}`)
	}
	h := newTestDemo(t, api, "http://127.0.0.1:1")

	body := send(t, h, entity.RoleTracker, http.MethodGet, "/demo/cargoes/"+cargoID, nil).Body.String()

	assert.Contains(t, body, "vessel_position")
	assert.Contains(t, body, "45.5, -20.25")
	assert.Contains(t, body, "&#34;points&#34;:[{&#34;lat&#34;:45.5,&#34;lng&#34;:-20.25}]", "a corrected entry is not on the route")
	assert.Contains(t, body, "12.5, 12.5", "a corrected entry stays in the timeline")
}

func TestStaticFilesAndNewFormsAreServed(t *testing.T) {
	h := newTestDemo(t, newFakeAPI(t), "http://127.0.0.1:1")

	for _, path := range []string{"/demo/static/demo.js", "/demo/static/demo.css"} {
		assert.Equal(t, http.StatusOK, send(t, h, entity.RoleViewer, http.MethodGet, path, nil).Code, path)
	}
	assert.Contains(t, send(t, h, entity.RoleOperator, http.MethodGet, "/demo/new/cargo", nil).Body.String(), `name="idempotency_key"`)
	assert.Contains(t, send(t, h, entity.RoleFleetAdmin, http.MethodGet, "/demo/new/vessel", nil).Body.String(), `hx-post="/demo/vessels"`)
	assert.Contains(t, send(t, h, entity.RoleViewer, http.MethodGet, "/demo/new/facility", nil).Body.String(), "cannot add facilities")
	assert.Equal(t, http.StatusNotFound, send(t, h, entity.RoleViewer, http.MethodGet, "/demo/new/ship", nil).Code)
	assert.Equal(t, http.StatusOK, send(t, h, entity.RoleViewer, http.MethodGet, "/livez", nil).Code)
}
