//go:build integration

package webserver_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (env cargoEnv) changeStatus(path, key, version, status string) *httptest.ResponseRecorder {
	return env.do(http.MethodPatch, path+"/status", key, `{"status":"`+status+`"}`, `"`+version+`"`)
}

func (env cargoEnv) report(path, key, body string) *httptest.ResponseRecorder {
	return env.do(http.MethodPost, path+"/tracking", key, body)
}

// tick moves the test clock a second forward, so the next write is recorded after the last one.
func (env cargoEnv) tick() {
	next := env.clock.Load().Add(time.Second)
	env.clock.Store(&next)
}

func (env cargoEnv) moveVessel(t *testing.T, vessel map[string]any, location string) {
	t.Helper()
	env.tick()
	rec := env.do(http.MethodPut, vesselPath(vessel, "/location"), env.fleetAdmin, `{"location":`+location+`}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// history reads every page of the cargo's history with key, pageSize items at a time.
func (env cargoEnv) history(t *testing.T, path, key string, pageSize int) []map[string]any {
	t.Helper()
	var items []map[string]any
	cursor := ""
	for range 50 {
		rec := env.do(http.MethodGet, fmt.Sprintf("%s/tracking?limit=%d&cursor=%s", path, pageSize, cursor), key, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var page struct {
			Data       []map[string]any `json:"data"`
			NextCursor *string          `json:"next_cursor"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		items = append(items, page.Data...)
		if page.NextCursor == nil {
			return items
		}
		cursor = *page.NextCursor
	}
	t.Fatal("the history never ended")
	return nil
}

func sources(items []map[string]any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		call := fmt.Sprint(item["source"])
		if location, ok := item["location"].(map[string]any); ok && location["facility_code"] != nil &&
			(call == "arrival" || call == "departure") {
			call += " " + fmt.Sprint(location["facility_code"])
		}
		out = append(out, call)
	}
	return out
}

func (env cargoEnv) rows(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	require.NoError(t, env.observer.QueryRow(t.Context(), query, args...).Scan(&count))
	return count
}

func cargoID(path string) string { return strings.TrimPrefix(path, cargoPath+"/") }

func TestStatusChangesWriteOneEntryAndOneEventEach(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Status","capacity_tonnes":30,"location":{"facility_code":"NLRTM"}}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	entries := func() int {
		return env.rows(t, `SELECT count(*) FROM tracking_entries WHERE cargo_id = $1`, cargoID(path))
	}
	events := func() int { return env.rows(t, `SELECT count(*) FROM outbox WHERE aggregate_id = $1`, cargoID(path)) }
	require.Equal(t, 1, entries(), "the booking writes its created entry")
	assert.Equal(t, 0, events(), "a booking is not a status change")

	cargoProblem(t, env.changeStatus(path, env.operatorA, "1", "delivered"), http.StatusConflict, "cargo.invalid_transition")
	cargoProblem(t, env.changeStatus(path, env.operatorA, "1", "pending"), http.StatusConflict, "cargo.invalid_transition")
	cargoProblem(t, env.changeStatus(path, env.operatorA, "1", "cancelled"), http.StatusUnprocessableEntity, "validation.failed")
	cargoProblem(t, env.do(http.MethodPatch, path+"/status", env.operatorA, `{"status":"in_transit"}`),
		http.StatusPreconditionRequired, "precondition.required")
	cargoProblem(t, env.changeStatus(path, env.operatorB, "1", "in_transit"), http.StatusNotFound, "cargo.not_found")
	cargoProblem(t, env.changeStatus(path, env.viewerA, "1", "in_transit"), http.StatusForbidden, "auth.forbidden")
	assert.Equal(t, 1, entries(), "a refused change writes nothing")
	assert.Equal(t, 0, events())

	env.tick()
	rec := env.changeStatus(path, env.operatorA, "1", "in_transit")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, `"2"`, rec.Header().Get("ETag"))
	env.tick()
	rec = env.changeStatus(path, env.tracker, "2", "delivered")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "delivered", decodeBody(t, rec)["status"])
	assert.Equal(t, 3, entries())
	assert.Equal(t, 2, events())

	items := env.history(t, path, env.tracker, 100)
	require.Equal(t, []string{"created", "status_change", "status_change"}, sources(items))
	doorLocation := map[string]any{"latitude": 12.345678, "longitude": -98.765432, "facility_code": nil}
	assert.Equal(t, doorLocation, items[0]["location"], "the created entry is at the origin (Q35)")
	assert.Equal(t, map[string]any{"latitude": 51.948, "longitude": 4.142, "facility_code": "NLRTM"},
		items[1]["location"], "in_transit is at the vessel's location")
	assert.Equal(t, doorLocation, items[2]["location"], "delivered is at the destination (Q35)")
	assert.Equal(t, []any{"pending", "in_transit", "delivered"},
		[]any{items[0]["status_at_time"], items[1]["status_at_time"], items[2]["status_at_time"]})

	var payloads []map[string]any
	rows, err := env.observer.Query(t.Context(), `SELECT payload FROM outbox WHERE aggregate_id = $1 ORDER BY id`, cargoID(path))
	require.NoError(t, err)
	for rows.Next() {
		var payload map[string]any
		require.NoError(t, rows.Scan(&payload))
		assert.NotEmpty(t, payload["event_id"])
		assert.NotEmpty(t, payload["occurred_at"])
		payloads = append(payloads, map[string]any{"cargo_id": payload["cargo_id"], "old_status": payload["old_status"], "new_status": payload["new_status"]})
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []map[string]any{
		{"cargo_id": cargoID(path), "old_status": "pending", "new_status": "in_transit"},
		{"cargo_id": cargoID(path), "old_status": "in_transit", "new_status": "delivered"},
	}, payloads)
	cargoProblem(t, env.changeStatus(path, env.operatorA, "3", "in_transit"), http.StatusConflict, "cargo.invalid_transition")
}

func TestConcurrentStatusChangesGiveOneSuccessAndOneStaleVersion(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Race","capacity_tonnes":30,"location":{"facility_code":"NLRTM"}}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")

	first, second := raceCargoRequests(
		func() *httptest.ResponseRecorder { return env.changeStatus(path, env.operatorA, "1", "in_transit") },
		func() *httptest.ResponseRecorder { return env.changeStatus(path, env.operatorA, "1", "in_transit") },
	)

	assert.ElementsMatch(t, []int{http.StatusOK, http.StatusPreconditionFailed}, []int{first.Code, second.Code},
		"%s / %s", first.Body, second.Body)
	assert.Equal(t, 2, env.rows(t, `SELECT count(*) FROM tracking_entries WHERE cargo_id = $1`, cargoID(path)))
	assert.Equal(t, 1, env.rows(t, `SELECT count(*) FROM outbox WHERE aggregate_id = $1`, cargoID(path)))
}

func TestCancellationWritesItsEntryAndEvent(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Cancel","capacity_tonnes":30}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	env.tick()

	rec := env.do(http.MethodPost, path+"/cancel", env.operatorA, "", `"1"`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	items := env.history(t, path, env.tracker, 100)
	require.Equal(t, []string{"created", "status_change"}, sources(items))
	assert.Equal(t, "cancelled", items[1]["status_at_time"])
	assert.Nil(t, items[1]["location"], "the vessel had no location to record")
	assert.Equal(t, 1, env.rows(t, `SELECT count(*) FROM outbox
		WHERE aggregate_id = $1 AND payload->>'old_status' = 'pending' AND payload->>'new_status' = 'cancelled'`, cargoID(path)))
}

func TestHistoryCannotBeChangedEvenWithSQL(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Ledger","capacity_tonnes":30}`)
	env.book(t, env.operatorA, vessel["id"], "1")
	for _, statement := range []string{
		`UPDATE tracking_entries SET note = 'rewritten'`,
		`DELETE FROM tracking_entries`,
		`TRUNCATE tracking_entries CASCADE`,
	} {
		_, err := env.observer.Exec(t.Context(), statement)
		require.Error(t, err, statement)
		assert.Contains(t, err.Error(), "add-only", statement)
	}
	assert.Equal(t, 1, env.rows(t, `SELECT count(*) FROM tracking_entries`))
}

func TestManualEntriesAndCorrections(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Reports","capacity_tonnes":30,"location":{"facility_code":"NLRTM"}}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	at := `{"location":{"facility_code":"BEANR"},"note":"Gate in"}`

	problem := cargoProblem(t, env.report(path, env.tracker, `{"note":"Where?"}`), http.StatusUnprocessableEntity, "validation.failed")
	assert.Equal(t, []string{"location"}, problemFields(t, problem))
	cargoProblem(t, env.report(path, env.operatorB, at), http.StatusNotFound, "cargo.not_found")
	cargoProblem(t, env.report(path, env.viewerA, at), http.StatusForbidden, "auth.forbidden")
	cargoProblem(t, env.do(http.MethodGet, path+"/tracking", env.operatorB, ""), http.StatusNotFound, "cargo.not_found")

	env.tick()
	rec := env.report(path, env.tracker, at)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	platform := decodeBody(t, rec)
	assert.Equal(t, "manual", platform["source"])
	assert.Equal(t, "internal", platform["visibility"], "a platform report defaults to internal (Q34)")
	assert.Equal(t, "pending", platform["status_at_time"])
	assert.Equal(t, map[string]any{"latitude": 51.263, "longitude": 4.398, "facility_code": "BEANR"}, platform["location"])

	env.tick()
	rec = env.report(path, env.operatorA, `{"location":`+door+`,"visibility":"internal"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	own := decodeBody(t, rec)
	assert.Equal(t, "customer", own["visibility"], "the owner's reports are always for the customer")
	assert.Equal(t, map[string]any{"facility_code": nil}, own["location"], "the owner gets the customer view back")
	assert.Nil(t, own["created_by"])

	created := env.history(t, path, env.tracker, 100)[0]
	problem = cargoProblem(t, env.report(path, env.tracker, fmt.Sprintf(`{"location":%s,"corrects_id":%q}`, door, platform["id"])),
		http.StatusUnprocessableEntity, "validation.failed")
	assert.Equal(t, []string{"note"}, problemFields(t, problem))
	cargoProblem(t, env.report(path, env.tracker, fmt.Sprintf(`{"location":%s,"corrects_id":%q,"note":"x"}`, door, created["id"])),
		http.StatusUnprocessableEntity, "tracking.not_correctable")
	cargoProblem(t, env.report(path, env.tracker, fmt.Sprintf(`{"location":%s,"corrects_id":"019af0d0-0000-7000-8000-00000000ffff","note":"x"}`, door)),
		http.StatusNotFound, "tracking.not_found")

	// Closed cargo takes no new reports, but its history can still be corrected (UC-14).
	env.tick()
	require.Equal(t, http.StatusOK, env.changeStatus(path, env.operatorA, "1", "in_transit").Code)
	env.tick()
	require.Equal(t, http.StatusOK, env.changeStatus(path, env.operatorA, "2", "delivered").Code)
	cargoProblem(t, env.report(path, env.tracker, at), http.StatusConflict, "tracking.cargo_closed")
	env.tick()
	correction := fmt.Sprintf(`{"location":{"facility_code":"NLRTM"},"corrects_id":%q,"note":"Wrong gate"}`, platform["id"])
	rec = env.report(path, env.tracker, correction)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	fixed := decodeBody(t, rec)
	assert.Equal(t, "correction", fixed["source"])
	assert.Equal(t, platform["recorded_at"], fixed["recorded_at"], "a correction keeps the corrected moment (Q41)")
	assert.Equal(t, "internal", fixed["visibility"], "a correction keeps the visibility of what it corrects")
	assert.Equal(t, "delivered", fixed["status_at_time"])
	cargoProblem(t, env.report(path, env.tracker, correction), http.StatusConflict, "tracking.already_corrected")

	items := env.history(t, path, env.tracker, 100)
	require.Equal(t, []string{"created", "manual", "correction", "manual", "status_change", "status_change"}, sources(items),
		"the correction stands where the wrong entry is")
	assert.Equal(t, fixed["id"], items[1]["corrected_by"])
	assert.Equal(t, platform["id"], items[2]["corrects_id"])
}

// A vessel carries cargo in transit, plus cargo that is waiting and cargo that already arrived. Moving
// the vessel logs one position, which only the in-transit histories show: raw to the platform, as
// facility calls to the customer.
func TestHistoryShowsTheVesselsTrackWhileInTransit(t *testing.T) {
	env := newCargoEnv(t)
	env.createWarehouseOfA(t)
	vessel := env.createVessel(t, `{"name":"Voyage","capacity_tonnes":30,"location":{"facility_code":"NLRTM"}}`)
	ownA := env.book(t, env.operatorA, vessel["id"], "1")
	ownB := env.book(t, env.operatorB, vessel["id"], "1")
	waiting := env.book(t, env.operatorA, vessel["id"], "1")
	arrived := env.book(t, env.operatorA, vessel["id"], "1")
	env.tick()
	require.Equal(t, http.StatusOK, env.changeStatus(arrived, env.operatorA, "1", "in_transit").Code)
	env.tick()
	require.Equal(t, http.StatusOK, env.changeStatus(arrived, env.operatorA, "2", "delivered").Code)
	env.tick()
	require.Equal(t, http.StatusOK, env.changeStatus(ownA, env.operatorA, "1", "in_transit").Code)
	require.Equal(t, http.StatusOK, env.changeStatus(ownB, env.operatorB, "1", "in_transit").Code)
	env.tick()
	report := env.report(ownA, env.tracker, `{"location":{"facility_code":"NLRTM"},"note":"Loaded","visibility":"customer"}`)
	require.Equal(t, http.StatusCreated, report.Code, report.Body.String())
	hidden := env.report(ownA, env.tracker, `{"location":{"facility_code":"NLRTM"},"note":"Seal checked"}`)
	require.Equal(t, http.StatusCreated, hidden.Code, hidden.Body.String())

	before := env.positions(t, vessel["id"])
	env.moveVessel(t, vessel, `{"latitude":52.5,"longitude":3.1}`)
	assert.Equal(t, before+1, env.positions(t, vessel["id"]), "one move logs one position, whatever the vessel carries")
	env.moveVessel(t, vessel, `{"facility_code":"ACME-WH01"}`)
	env.moveVessel(t, vessel, `{"facility_code":"SGSIN"}`)

	internal := env.history(t, ownA, env.tracker, 100)
	assert.Equal(t, []string{"created", "status_change", "manual", "manual", "vessel_position", "vessel_position", "vessel_position"},
		sources(internal))
	assert.Equal(t, map[string]any{"latitude": 52.5, "longitude": 3.1, "facility_code": nil}, internal[4]["location"])
	assert.NotEmpty(t, internal[4]["created_by"])
	assert.Equal(t, internal, env.history(t, ownA, env.tracker, 2), "pages of two read the same history")
	assert.Equal(t, []string{"created", "status_change", "vessel_position", "vessel_position", "vessel_position"},
		sources(env.history(t, ownB, env.tracker, 100)), "every cargo in transit shows the same positions")
	for _, path := range []string{waiting, arrived} {
		assert.NotContains(t, sources(env.history(t, path, env.tracker, 100)), "vessel_position",
			"positions outside the transit are not part of %s", path)
	}

	customerA := env.history(t, ownA, env.operatorA, 100)
	assert.Equal(t, []string{
		"created", "status_change", "manual",
		"departure NLRTM", "arrival ACME-WH01", "departure ACME-WH01", "arrival SGSIN",
	}, sources(customerA), "facility calls, the customer's own report, no internal report (Q34)")
	for _, item := range customerA {
		assert.NotContains(t, item, "created_by")
		assert.NotContains(t, item, "corrected_by")
		if location, ok := item["location"].(map[string]any); ok {
			assert.NotContains(t, location, "latitude", "no coordinates in the customer view")
		}
	}
	assert.Equal(t, customerA, env.history(t, ownA, env.operatorA, 1), "pages of one read the same view")
	assert.Equal(t, []string{"created", "status_change", "departure NLRTM", "arrival SGSIN"},
		sources(env.history(t, ownB, env.operatorB, 100)), "B never learns of A's private warehouse")
}

// A customer system may not correct an entry it cannot see: the answer is the one for an unknown id,
// so it does not learn the entry exists (Q34).
func TestACustomerCannotCorrectAnEntryItCannotSee(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Hidden","capacity_tonnes":30,"location":{"facility_code":"NLRTM"}}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	env.tick()
	rec := env.report(path, env.tracker, `{"location":{"facility_code":"NLRTM"},"note":"Seal checked"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	internal := decodeBody(t, rec)
	require.Equal(t, "internal", internal["visibility"])
	correct := func(id any) map[string]any {
		body := fmt.Sprintf(`{"location":%s,"corrects_id":%q,"note":"Wrong seal"}`, door, id)
		problem := cargoProblem(t, env.report(path, env.operatorA, body), http.StatusNotFound, "tracking.not_found")
		delete(problem, "request_id")
		return problem
	}

	hidden := correct(internal["id"])

	assert.Equal(t, correct("019af0d0-0000-7000-8000-00000000ffff"), hidden, "the same answer as an unknown entry")
	assert.Equal(t, 0, env.rows(t, `SELECT count(*) FROM tracking_entries WHERE source = 'correction'`))
}

// In the customer view a sea position gives no item, so a page can use every row it read and still hold
// fewer than limit items: the history must go on to its end.
func TestACustomerPagesThroughPositionsAtSea(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Ocean","capacity_tonnes":30,"location":{"facility_code":"NLRTM"}}`)
	path := env.book(t, env.operatorA, vessel["id"], "1")
	env.tick()
	require.Equal(t, http.StatusOK, env.changeStatus(path, env.operatorA, "1", "in_transit").Code)
	for i := range 6 {
		env.moveVessel(t, vessel, fmt.Sprintf(`{"latitude":%d.5,"longitude":3.1}`, 40+i))
	}
	env.moveVessel(t, vessel, `{"facility_code":"SGSIN"}`)

	whole := env.history(t, path, env.operatorA, 100)
	require.Equal(t, []string{"created", "status_change", "departure NLRTM", "arrival SGSIN"}, sources(whole))
	for _, size := range []int{1, 2, 3} {
		assert.Equal(t, whole, env.history(t, path, env.operatorA, size), "pages of %d read every item once", size)
	}
}
