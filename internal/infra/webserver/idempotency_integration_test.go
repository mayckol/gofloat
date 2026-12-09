//go:build integration

package webserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
)

// post sends a POST with the given Idempotency-Key values, one header line each.
func (env cargoEnv) post(path, apiKey, body string, idempotencyKeys ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("X-API-Key", apiKey)
	req.Header.Set("Content-Type", "application/json")
	for _, key := range idempotencyKeys {
		req.Header.Add("Idempotency-Key", key)
	}
	rec, _ := serveRequest(env.srv, zapcore.WarnLevel, req)
	return rec
}

func (env cargoEnv) cargoesOn(t *testing.T, vessel any) int {
	t.Helper()
	return env.rows(t, `SELECT count(*) FROM cargoes WHERE vessel_id = $1`, vessel)
}

func (env cargoEnv) keyRows(t *testing.T) int {
	t.Helper()
	return env.rows(t, `SELECT count(*) FROM idempotency_keys`)
}

func TestBookingWithAKeyRunsOnceAndReplaysItsAnswer(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Replay","capacity_tonnes":30}`)
	body := cargoRequest(vessel["id"], "2")

	first := env.post(cargoPath, env.operatorA, body, "order-8812-line-2")
	require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
	retry := env.post(cargoPath, env.operatorA, body, "order-8812-line-2")
	require.Equal(t, http.StatusCreated, retry.Code, retry.Body.String())
	assert.JSONEq(t, first.Body.String(), retry.Body.String())
	for _, header := range []string{"ETag", "Location", "Content-Type"} {
		assert.Equal(t, first.Header().Get(header), retry.Header().Get(header), header)
	}
	assert.Equal(t, 1, env.cargoesOn(t, vessel["id"]), "the retry booked nothing")
	env.load(t, vessel["id"], "2.000")

	changed := env.post(cargoPath, env.operatorA, cargoRequest(vessel["id"], "3"), "order-8812-line-2")
	cargoProblem(t, changed, http.StatusUnprocessableEntity, "idempotency.key_reused")
	spaced := env.post(cargoPath, env.operatorA, body+" ", "order-8812-line-2")
	cargoProblem(t, spaced, http.StatusUnprocessableEntity, "idempotency.key_reused")

	second := env.post(cargoPath, env.operatorA, body, "order-8812-line-3")
	require.Equal(t, http.StatusCreated, second.Code, "the key names the operation: an identical cargo with its own key is booked")
	other := env.post(cargoPath, env.operatorB, body, "order-8812-line-2")
	require.Equal(t, http.StatusCreated, other.Code, "keys belong to one client")
	assert.Equal(t, 3, env.cargoesOn(t, vessel["id"]))
	assert.Equal(t, 3, env.keyRows(t))
	unkeyed := env.post(cargoPath, env.operatorA, body)
	require.Equal(t, http.StatusCreated, unkeyed.Code)
	assert.Equal(t, 3, env.keyRows(t), "no key, no record")
}

func TestConcurrentRetriesWithOneKeyBookOnce(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Stampede","capacity_tonnes":30}`)
	body := cargoRequest(vessel["id"], "1")

	replies := make([]*httptest.ResponseRecorder, 10)
	var requests sync.WaitGroup
	start := make(chan struct{})
	for i := range replies {
		requests.Go(func() {
			<-start
			replies[i] = env.post(cargoPath, env.operatorA, body, "stampede")
		})
	}
	close(start)
	requests.Wait()

	ids := map[any]bool{}
	for _, reply := range replies {
		switch reply.Code {
		case http.StatusCreated:
			ids[decodeBody(t, reply)["id"]] = true
		case http.StatusConflict:
			cargoProblem(t, reply, http.StatusConflict, "idempotency.in_progress")
		default:
			t.Errorf("unexpected answer %d: %s", reply.Code, reply.Body)
		}
	}
	assert.Len(t, ids, 1, "every success is the same cargo")
	assert.Equal(t, 1, env.cargoesOn(t, vessel["id"]))
}

func TestARetryWhileTheFirstAttemptRunsWaitsTwoSecondsThenGets409(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Waiting","capacity_tonnes":30}`)
	body := cargoRequest(vessel["id"], "1")
	first, err := env.observer.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Rollback(context.WithoutCancel(t.Context())) })
	_, err = first.Exec(t.Context(), `INSERT INTO idempotency_keys (client_id, method, path, key, request_hash, created_at, expires_at)
		VALUES ($1, 'POST', $2, 'slow', decode(repeat('ab', 32), 'hex'), now(), now() + interval '1 day')`, env.clientA, cargoPath)
	require.NoError(t, err)

	started := time.Now()
	busy := env.post(cargoPath, env.operatorA, body, "slow")
	waited := time.Since(started)

	cargoProblem(t, busy, http.StatusConflict, "idempotency.in_progress")
	assert.Equal(t, "1", busy.Header().Get("Retry-After"))
	assert.GreaterOrEqual(t, waited, 2*time.Second)
	assert.Less(t, waited, 5*time.Second)
	require.NoError(t, first.Rollback(t.Context()))
	retry := env.post(cargoPath, env.operatorA, body, "slow")
	assert.Equal(t, http.StatusCreated, retry.Code, "a first attempt that rolled back leaves the key free: %s", retry.Body)
}

func TestAFreshKeyWaitsOnABusyVesselLongerThanTheClaimTimeout(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Busy","capacity_tonnes":30}`)
	blocker := env.holdVessel(t, vessel["id"])
	reply := make(chan *httptest.ResponseRecorder, 1)
	go func() { reply <- env.post(cargoPath, env.operatorA, cargoRequest(vessel["id"], "1"), "patient") }()
	env.waitForLocks(t, "vessels", "RowShareLock", 1)

	time.Sleep(2500 * time.Millisecond)
	require.NoError(t, blocker.Rollback(t.Context()))

	booked := <-reply
	assert.Equal(t, http.StatusCreated, booked.Code, "the 2 s limit applies to the key claim only: %s", booked.Body)
	assert.Equal(t, 1, env.keyRows(t))
}

func TestAFailedRequestLeavesNoKeyAndAnExpiredKeyRunsAgain(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Expiry","capacity_tonnes":30}`)

	full := env.post(cargoPath, env.operatorA, cargoRequest(vessel["id"], "31"), "retry-me")
	cargoProblem(t, full, http.StatusUnprocessableEntity, "vessel.over_capacity")
	assert.Equal(t, 0, env.keyRows(t), "only successes are kept")
	first := env.post(cargoPath, env.operatorA, cargoRequest(vessel["id"], "1"), "retry-me")
	require.Equal(t, http.StatusCreated, first.Code, "a different body may reuse a key that kept nothing: %s", first.Body)

	_, err := env.observer.Exec(t.Context(), `UPDATE idempotency_keys SET expires_at = $1`, env.clock.Load())
	require.NoError(t, err)
	again := env.post(cargoPath, env.operatorA, cargoRequest(vessel["id"], "1"), "retry-me")
	require.Equal(t, http.StatusCreated, again.Code, again.Body.String())
	assert.NotEqual(t, decodeBody(t, first)["id"], decodeBody(t, again)["id"], "an expired key counts as absent")
	replay := env.post(cargoPath, env.operatorA, cargoRequest(vessel["id"], "1"), "retry-me")
	assert.JSONEq(t, again.Body.String(), replay.Body.String(), "the retry replays the new answer")
	assert.Equal(t, 2, env.cargoesOn(t, vessel["id"]))
	assert.Equal(t, 1, env.keyRows(t))
}

func TestATrackingReportWithAKeyAddsOneEntry(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Reported","capacity_tonnes":30}`)
	first := env.book(t, env.operatorA, vessel["id"], "1")
	second := env.book(t, env.operatorA, vessel["id"], "1")
	report := `{"location":{"facility_code":"NLRTM"},"note":"Gate in"}`
	entries := func(path string) int {
		return env.rows(t, `SELECT count(*) FROM tracking_entries WHERE cargo_id = $1`, cargoID(path))
	}

	created := env.post(first+"/tracking", env.operatorA, report, "gate-in")
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	replayed := env.post(first+"/tracking", env.operatorA, report, "gate-in")
	require.Equal(t, http.StatusCreated, replayed.Code)
	assert.JSONEq(t, created.Body.String(), replayed.Body.String())
	assert.Equal(t, 2, entries(first), "the created entry and one report")

	other := env.post(second+"/tracking", env.operatorA, report, "gate-in")
	require.Equal(t, http.StatusCreated, other.Code, "keys are scoped to the real path")
	assert.NotEqual(t, decodeBody(t, created)["id"], decodeBody(t, other)["id"])
	assert.Equal(t, 2, entries(second))
}

func TestOtherRoutesIgnoreTheKey(t *testing.T) {
	env := newCargoEnv(t)
	body := `{"name":"Ignored","capacity_tonnes":30}`
	invalid := strings.Repeat("k", 300)

	created := env.post("/api/v1/vessels", env.fleetAdmin, body, invalid)
	require.Equal(t, http.StatusCreated, created.Code, "a key that would be a 400 on a cargo route is not read here: %s", created.Body)
	retry := env.post("/api/v1/vessels", env.fleetAdmin, body, "same-key")
	cargoProblem(t, retry, http.StatusConflict, "vessel.name_taken")
	assert.Equal(t, 0, env.keyRows(t))
}

func TestAnInvalidKeyIsRefusedBeforeAnythingIsBooked(t *testing.T) {
	env := newCargoEnv(t)
	vessel := env.createVessel(t, `{"name":"Strict","capacity_tonnes":30}`)
	body := cargoRequest(vessel["id"], "1")
	for name, keys := range map[string][]string{
		"empty":        {""},
		"too long":     {strings.Repeat("k", 256)},
		"not ASCII":    {"café"},
		"a tab":        {"a\tb"},
		"sent twice":   {"one", "two"},
		"invalid body": {strings.Repeat("k", 256)},
	} {
		t.Run(name, func(t *testing.T) {
			sent := body
			if name == "invalid body" {
				sent = `{}`
			}
			cargoProblem(t, env.post(cargoPath, env.operatorA, sent, keys...), http.StatusBadRequest, "request.malformed")
		})
	}
	cargoProblem(t, env.post(cargoPath, env.viewerA, body, ""), http.StatusForbidden, "auth.forbidden")
	longest := env.post(cargoPath, env.operatorA, body, strings.Repeat("~", 255))
	assert.Equal(t, http.StatusCreated, longest.Code, "255 printable characters are a key: %s", longest.Body)
	assert.Equal(t, 1, env.cargoesOn(t, vessel["id"]))
}
