//go:build integration

package webserver_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/repository"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/internal/testdb"
	"github.com/mayckol/gofloat/pkg/apperr"
)

const logisticsSitesPath = "/api/v1/logistics-sites"

func TestLogisticsSitesCreateRejectsMalformedAndInvalidObjectsWithoutInsertingRows(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	before := api.catalogKeys(t)
	logisticsSitesProblem(t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", "null"), 400, "request.malformed")
	assert.Equal(t, before, api.catalogKeys(t))
	trailing := `{"owner_client_id":42} {}`
	logisticsSitesProblem(t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", trailing), 400, "request.malformed")
	assert.Equal(t, before, api.catalogKeys(t))

	public := api.createBody("USZZ9", "Rejected site", "warehouse", "")
	private := api.createBody("ACME-WH01", "Rejected site", "warehouse", "owner")
	for _, tc := range []struct {
		name, body string
		fields     []string
	}{
		{"missing fields", "{}", []string{"code", "name", "kind", "latitude", "longitude"}},
		{"private code too short", strings.Replace(private, "ACME-WH01", "AB", 1), []string{"code"}},
		{"private code too long", strings.Replace(private, "ACME-WH01", "ABCDEFGHIJKLMNOPQ", 1), []string{"code"}},
		{"private code starts with hyphen", strings.Replace(private, "ACME-WH01", "-ACME", 1), []string{"code"}},
		{"private code is lowercase", strings.Replace(private, "ACME-WH01", "acme", 1), []string{"code"}},
		{"private code is a JSON number", strings.Replace(private, `"ACME-WH01"`, "123", 1), []string{"code"}},
		{"public code is not UN/LOCODE", strings.Replace(public, "USZZ9", "ACME-WH01", 1), []string{"code"}},
		{"public code excludes zero", strings.Replace(public, "USZZ9", "USZZ0", 1), []string{"code"}},
		{"UN/LOCODE excludes one", strings.TrimSuffix(private, "}") + `,"unlocode":"USZZ1"}`, []string{"unlocode"}},
		{"public UN/LOCODE differs", strings.TrimSuffix(public, "}") + `,"unlocode":"USZZ8"}`, []string{"unlocode"}},
		{"oversized name", api.createBody("USZZ9", strings.Repeat("港", 201), "warehouse", ""), []string{"name"}},
		{"blank name", api.createBody("USZZ9", " \t", "warehouse", ""), []string{"name"}},
		{"name contains NUL", strings.Replace(public, "Rejected site", `Port\u0000Name`, 1), []string{"name"}},
		{"invalid kind", strings.Replace(private, "warehouse", "port", 1), []string{"kind"}},
		{"latitude outside range", strings.Replace(private, "-23.930001", "-90.000001", 1), []string{"latitude"}},
		{"longitude outside range", strings.Replace(private, "-46.340001", "180.000001", 1), []string{"longitude"}},
		{"excess precision", strings.Replace(private, "-23.930001", "1.2345678", 1), []string{"latitude"}},
		{"precision would round in float64", strings.Replace(private, "-23.930001", "90.00000000000000001", 1), []string{"latitude"}},
		{"JSON string coordinate", strings.Replace(private, "-46.340001", `"-46.34"`, 1), []string{"longitude"}},
		{"null coordinate in an object", strings.Replace(private, "-46.340001", "null", 1), []string{"longitude"}},
		{"wrong types are reported together", `{"code":"USZZ9","name":98765,"kind":true,"latitude":0,"longitude":0,"unlocode":[],"owner_client_id":42}`, []string{"kind", "name", "owner_client_id", "unlocode"}},
		{"owner is not a UUID", strings.Replace(private, api.callers["owner"].id.String(), "not-a-uuid", 1), []string{"owner_client_id"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logisticsSitesFieldErrors(t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", tc.body), tc.fields...)
			assert.Equal(t, before, api.catalogKeys(t))
		})
	}
	unknownOwner := strings.Replace(private, api.callers["owner"].id.String(), "00000000-0000-0000-0000-000000000001", 1)
	logisticsSitesProblem(t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", unknownOwner), 422, "logistics_site.owner_not_found")
	assert.Equal(t, before, api.catalogKeys(t))
}

func TestLogisticsSitesConflictsPreserveCodesAndReserveActiveNamesAcrossOwners(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	original := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + original.Code
	retry := api.createBody(original.Code, original.Name, string(original.Kind), "owner")
	replacement := api.createBody("OTHER-WH01", "ACME WAREHOUSE", "warehouse", "other")
	for _, tc := range []struct{ body, code string }{
		{retry, "logistics_site.code_taken"}, {replacement, "logistics_site.name_taken"},
	} {
		before := api.catalogKeys(t)
		row := api.storedRow(t, original.Code)
		logisticsSitesProblem(t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", tc.body), 409, tc.code)
		assert.Equal(t, before, api.catalogKeys(t))
		assert.Equal(t, row, api.storedRow(t, original.Code))
	}
	deactivated := api.request(t, "admin", http.MethodPost, path+"/deactivate", `"1"`, "")
	logisticsSitesJSON[logisticsSiteDocument](t, deactivated, 200, "application/json")
	before := api.catalogKeys(t)
	row := api.storedRow(t, original.Code)
	logisticsSitesProblem(t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", retry), 409, "logistics_site.code_taken")
	assert.Equal(t, before, api.catalogKeys(t))
	assert.Equal(t, row, api.storedRow(t, original.Code))
	logisticsSitesJSON[logisticsSiteDocument](t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", replacement), 201, "application/json")
	third := api.createBody("THIRD-WH01", "Third Warehouse", "warehouse", "owner")
	logisticsSitesJSON[logisticsSiteDocument](t, api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", third), 201, "application/json")

	for _, tc := range []struct{ code, method, suffix, tag, body string }{
		{"THIRD-WH01", http.MethodPatch, "", `"1"`, `{"name":"Acme warehouse"}`},
		{original.Code, http.MethodPost, "/reactivate", `"2"`, ""},
	} {
		t.Run(tc.code, func(t *testing.T) {
			row := api.storedRow(t, tc.code)
			detail := logisticsSitesPath + "/" + tc.code
			reply := api.request(t, "fleet", tc.method, detail+tc.suffix, tc.tag, tc.body)
			logisticsSitesProblem(t, reply, 409, "logistics_site.name_taken")
			assert.Equal(t, row, api.storedRow(t, tc.code))
			get := api.request(t, "fleet", http.MethodGet, detail+"?include_inactive=true", "", "")
			require.Equal(t, 200, get.status)
			assert.Equal(t, tc.tag, get.header.Get("ETag"))
		})
	}

	renamed := api.request(t, "fleet", http.MethodPatch, path, `"2"`, `{"name":"Acme Annex"}`)
	assert.Equal(t, "Acme Annex", logisticsSitesJSON[logisticsSiteDocument](t, renamed, 200, "application/json").Name)
	active := api.request(t, "fleet", http.MethodPost, path+"/reactivate", `"3"`, "")
	site := logisticsSitesJSON[logisticsSiteDocument](t, active, 200, "application/json")
	assert.Equal(t, original.Code, site.Code)
	assert.Equal(t, "Acme Annex", site.Name)
	assert.Nil(t, site.DeactivatedAt)
	assert.Equal(t, `"4"`, active.header.Get("ETag"))
}

func TestLogisticsSitesPatchRejectionsPreserveTheEntireRowAndItsETag(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	created := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + created.Code
	before := api.storedRow(t, created.Code)
	get := api.request(t, "owner", http.MethodGet, path, "", "")
	require.Equal(t, 200, get.status)
	tag := get.header.Get("ETag")
	require.Equal(t, `"1"`, tag)

	assertUnchanged := func(t *testing.T) {
		t.Helper()
		assert.Equal(t, before, api.storedRow(t, created.Code), "complete stored row")
		reply := api.request(t, "owner", http.MethodGet, path, "", "")
		require.Equal(t, 200, reply.status)
		assert.Equal(t, tag, reply.header.Get("ETag"))
	}

	logisticsSitesProblem(t, api.request(t, "fleet", http.MethodPatch, path, tag, "null"), 400, "request.malformed")
	assertUnchanged(t)
	for _, field := range []string{
		"extra", "code", "unlocode", "owner_client_id", "version", "created_at", "created_by", "updated_at", "updated_by", "deactivated_at", "deactivated_by",
	} {
		t.Run(field, func(t *testing.T) {
			reply := api.request(t, "fleet", http.MethodPatch, path, tag, fmt.Sprintf(`{%q:null}`, field))
			logisticsSitesProblem(t, reply, 400, "request.malformed")
			assertUnchanged(t)
		})
	}
	for _, tc := range []struct {
		name, body string
		fields     []string
	}{
		{"string latitude", `{"latitude":"34"}`, []string{"latitude"}},
		{"null name", `{"name":null}`, []string{"name"}},
		{"invalid kind", `{"kind":"port"}`, []string{"kind"}},
		{"latitude out of range", `{"latitude":90.000001}`, []string{"latitude"}},
		{"longitude out of range", `{"longitude":-180.000001}`, []string{"longitude"}},
		{"excess precision", `{"latitude":1.2345678}`, []string{"latitude"}},
		{"excess precision with exponent", `{"longitude":12345678e-7}`, []string{"longitude"}},
		{"type, range and precision errors together", `{"name":12,"latitude":90.000001,"longitude":1.2345678}`, []string{"name", "latitude", "longitude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logisticsSitesFieldErrors(t, api.request(t, "fleet", http.MethodPatch, path, tag, tc.body), tc.fields...)
			assertUnchanged(t)
		})
	}
}

func TestLogisticsSitesRejectsOversizedRenameOfAnInactiveLogisticsSite(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	created := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + created.Code
	deactivated := api.request(t, "fleet", http.MethodPost, path+"/deactivate", `"1"`, "")
	require.NotNil(t, logisticsSitesJSON[logisticsSiteDocument](t, deactivated, 200, "application/json").DeactivatedAt)
	before := api.storedRow(t, created.Code)

	body := fmt.Sprintf(`{"name":%q}`, strings.Repeat("港", 201))
	logisticsSitesFieldErrors(t, api.request(t, "fleet", http.MethodPatch, path, `"2"`, body), "name")
	assert.Equal(t, before, api.storedRow(t, created.Code), "rejected rename changed the stored row")
}

func TestLogisticsSitesChangesUpdateAuditFieldsAndStateRepeatsPreserveTheRow(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	before := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + before.Code
	admin, fleet := api.callers["admin"].id, api.callers["fleet"].id
	for _, tc := range []struct {
		method, suffix, caller, tag, body, nextTag string
		actor                                      uuid.UUID
	}{
		{http.MethodPatch, "", "admin", `"1"`, `{"name":"Acme Annex","latitude":1234567e-6}`, `"2"`, admin},
		{http.MethodPost, "/deactivate", "fleet", `"2"`, "", `"3"`, fleet},
		{http.MethodPost, "/reactivate", "admin", `"3"`, "", `"4"`, admin},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			reply := api.request(t, tc.caller, tc.method, path+tc.suffix, tc.tag, tc.body)
			got := logisticsSitesJSON[logisticsSiteDocument](t, reply, 200, "application/json")
			assert.Equal(t, tc.nextTag, reply.header.Get("ETag"))
			want := before
			want.Version++
			want.UpdatedBy = tc.actor
			want.UpdatedAt = got.UpdatedAt
			switch tc.suffix {
			case "":
				want.Name, want.Latitude = "Acme Annex", 1.234567
			case "/deactivate":
				want.DeactivatedAt, want.DeactivatedBy = &got.UpdatedAt, &tc.actor
			case "/reactivate":
				want.DeactivatedAt, want.DeactivatedBy = nil, nil
			}
			assert.Equal(t, want, got)
			assert.True(t, got.UpdatedAt.After(before.UpdatedAt), "updated_at did not advance")
			before = got
			if tc.method == http.MethodPatch {
				return
			}
			row := api.storedRow(t, got.Code)
			otherAdmin := map[string]string{"fleet": "admin", "admin": "fleet"}[tc.caller]
			repeated := api.request(t, otherAdmin, tc.method, path+tc.suffix, tc.nextTag, "")
			assert.Equal(t, got, logisticsSitesJSON[logisticsSiteDocument](t, repeated, 200, "application/json"))
			assert.Equal(t, tc.nextTag, repeated.header.Get("ETag"))
			assert.Equal(t, row, api.storedRow(t, got.Code))
		})
	}
}

func TestLogisticsSitesConditionalWritesRejectMissingStaleAndUnknownVersions(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	site := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + site.Code
	before := api.storedRow(t, site.Code)
	for _, route := range []struct{ method, suffix, body string }{
		{http.MethodPatch, "", `{"name":"Changed"}`},
		{http.MethodPost, "/deactivate", ""},
		{http.MethodPost, "/reactivate", ""},
	} {
		t.Run(route.method+route.suffix, func(t *testing.T) {
			for _, tc := range []struct {
				path, tag string
				status    int
				code      string
			}{
				{path, "", 428, "precondition.required"},
				{path, `"2"`, 412, "precondition.failed"},
				{path, `1`, 412, "precondition.failed"},
				{path, `W/"1"`, 412, "precondition.failed"},
				{path, `*`, 412, "precondition.failed"},
				{path, `"1", "2"`, 412, "precondition.failed"},
				{logisticsSitesPath + "/MISSING", `"1"`, 404, "logistics_site.not_found"},
			} {
				t.Run(fmt.Sprintf("%d %q", tc.status, tc.tag), func(t *testing.T) {
					reply := api.request(t, "fleet", route.method, tc.path+route.suffix, tc.tag, route.body)
					logisticsSitesProblem(t, reply, tc.status, tc.code)
					assert.Equal(t, before, api.storedRow(t, site.Code))
				})
			}
		})
	}
}

func TestLogisticsSitesWritesRecheckAuthenticationAfterDatabaseWaits(t *testing.T) {
	for _, tt := range []struct {
		name, method, path, body, lockSQL string
		revoke                            bool
	}{
		{
			name: "patch expires while waiting for the row", method: http.MethodPatch, path: logisticsSitesPath + "/BRSSZ",
			body:    `{"name":"Expired edit"}`,
			lockSQL: "SELECT pg_backend_pid() FROM logistics_sites WHERE code = 'BRSSZ' FOR UPDATE",
		},
		{
			name: "patch is revoked while waiting for the row", method: http.MethodPatch, path: logisticsSitesPath + "/BRSSZ",
			body: `{"name":"Revoked edit"}`, revoke: true,
			lockSQL: "SELECT pg_backend_pid() FROM logistics_sites WHERE code = 'BRSSZ' FOR UPDATE",
		},
		{
			name: "rename expires while waiting for an active name", method: http.MethodPatch, path: logisticsSitesPath + "/BRSSZ",
			body:    `{"name":"Rotterdam"}`,
			lockSQL: "UPDATE logistics_sites SET name = 'Released name' WHERE code = 'NLRTM' RETURNING pg_backend_pid()",
		},
		{
			name: "create expires during insert", method: http.MethodPost, path: logisticsSitesPath,
			body:    `{"code":"ZZABC","name":"Expired create","kind":"terminal","latitude":5,"longitude":-10}`,
			lockSQL: "SELECT pg_backend_pid() FROM api_clients WHERE name = 'catalog-admin' FOR UPDATE",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkLogisticsSitesWriteAfterDatabaseWait(t, tt.method, tt.path, tt.body, tt.lockSQL, tt.revoke)
		})
	}
}

func checkLogisticsSitesWriteAfterDatabaseWait(t *testing.T, method, path, body, lockSQL string, revoke bool) {
	t.Helper()
	pool, _ := testdb.New(t)
	ctx := t.Context()
	repo := database.NewAPIAccessRepository(pool)
	admin := dbAuthClient(t, repo, "catalog-admin", entity.RoleAdmin)
	expiringKey, row := dbAuthKey(t, repo, admin.ID)
	readKey, _ := dbAuthKey(t, repo, admin.ID)
	expiry := row.ExpiresAt.Add(-30 * time.Minute)
	_, err := pool.Exec(ctx, "UPDATE api_keys SET expires_at = $1 WHERE key_id = $2", expiry, row.KeyID)
	require.NoError(t, err)
	var clock atomic.Int64
	clock.Store(expiry.Add(-time.Nanosecond).UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	tx := database.NewTxManager(pool)
	snapshot := dbAuthSnapshot(t, repo, dbAuthInterval, time.Minute)
	sites := service.NewLogisticsSites(repository.NewLogisticsSitesRepository(pool), tx, snapshot, now)
	server := httptest.NewServer(webserver.New(dbAuthOptions(snapshot, now, webserver.LogisticsSitesRoutes(sites))).Handler())
	t.Cleanup(server.Close)
	api := logisticsSitesAPI{server: server, pool: pool, callers: map[string]logisticsSitesCaller{
		"expiring": {admin.ID, expiringKey},
		"reader":   {admin.ID, readKey},
	}}

	const code = "BRSSZ"
	detail := logisticsSitesPath + "/" + code
	before := api.storedRow(t, code)
	keysBefore := api.catalogKeys(t)
	tag := ""
	if method == http.MethodPatch {
		tag = `"1"`
	}

	lock, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback(ctx) }()
	var pid int
	require.NoError(t, lock.QueryRow(ctx, lockSQL).Scan(&pid))
	reply := make(chan logisticsSitesReply, 1)
	go func() {
		reply <- api.request(t, "expiring", method, path, tag, body)
	}()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var blocked bool
		err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1::int = ANY (pg_blocking_pids(pid)))", pid).Scan(&blocked)
		if assert.NoError(c, err) {
			assert.True(c, blocked, "the admitted write is waiting for the database lock")
		}
	}, 5*time.Second, 10*time.Millisecond)
	if revoke {
		_, _, err := repo.RevokeKey(ctx, row.KeyID, "test")
		require.NoError(t, err)
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			_, found, err := snapshot.Lookup(row.KeyID)
			assert.NoError(c, err)
			assert.False(c, found, "the serving snapshot still has the revoked key")
		}, 5*time.Second, 10*time.Millisecond)
	} else {
		clock.Store(expiry.UnixNano())
	}
	require.NoError(t, lock.Commit(ctx))
	select {
	case response := <-reply:
		logisticsSitesProblem(t, response, 401, "auth.unauthenticated")
	case <-time.After(10 * time.Second):
		t.Fatal("write did not finish after the lock was released")
	}
	assert.Equal(t, before, api.storedRow(t, code))
	assert.Equal(t, keysBefore, api.catalogKeys(t))
	after := api.request(t, "reader", http.MethodGet, detail, "", "")
	require.Equal(t, 200, after.status)
	assert.Equal(t, `"1"`, after.header.Get("ETag"))
}

func TestLogisticsSitesCompetingPatchesCommitOneChangeAndCanRetryWithTheNewTag(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	site := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + site.Code
	names := []string{"First Edit", "Second Edit"}
	replies := make([]logisticsSitesReply, len(names))
	t.Run("competing requests", func(t *testing.T) {
		for i, name := range names {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				replies[i] = api.request(t, "fleet", http.MethodPatch, path, `"1"`, fmt.Sprintf(`{"name":%q}`, name))
			})
		}
	})
	require.ElementsMatch(t, []int{200, 412}, []int{replies[0].status, replies[1].status})
	winner, loser := 0, 1
	if replies[winner].status != 200 {
		winner, loser = loser, winner
	}
	logisticsSitesProblem(t, replies[loser], 412, "precondition.failed")
	after := logisticsSitesJSON[logisticsSiteDocument](t, replies[winner], 200, "application/json")
	assert.Equal(t, names[winner], after.Name)
	assert.Equal(t, int32(2), after.Version)
	read := api.request(t, "owner", http.MethodGet, path, "", "")
	assert.Equal(t, after, logisticsSitesJSON[logisticsSiteDocument](t, read, 200, "application/json"))
	tag := read.header.Get("ETag")
	require.Equal(t, `"2"`, tag)
	retry := api.request(t, "fleet", http.MethodPatch, path, tag, fmt.Sprintf(`{"name":%q}`, names[loser]))
	assert.Equal(t, names[loser], logisticsSitesJSON[logisticsSiteDocument](t, retry, 200, "application/json").Name)
	assert.Equal(t, `"3"`, retry.header.Get("ETag"))
}

type logisticsSitesCaller struct {
	id  uuid.UUID
	key string
}

type logisticsSitesAPI struct {
	server  *httptest.Server
	pool    *pgxpool.Pool
	callers map[string]logisticsSitesCaller
}

func newLogisticsSitesAPI(t *testing.T, seedDemo bool) logisticsSitesAPI {
	t.Helper()
	pool, _ := testdb.New(t)
	repo := database.NewAPIAccessRepository(pool)
	callers := make(map[string]logisticsSitesCaller)
	for name, role := range map[string]entity.Role{
		"owner": entity.RoleViewer, "other": entity.RoleViewer, "operator": entity.RoleOperator,
		"tracker": entity.RoleTracker, "fleet": entity.RoleFleetAdmin, "admin": entity.RoleAdmin,
	} {
		client := dbAuthClient(t, repo, name, role)
		key, _ := dbAuthKey(t, repo, client.ID)
		callers[name] = logisticsSitesCaller{client.ID, key}
	}
	if seedDemo {
		require.NoError(t, testdb.ApplyDemoSeed(t, pool))
		for _, name := range []string{"demo-operator", "demo-viewer", "demo-tracker"} {
			client, err := repo.ClientByName(t.Context(), name)
			require.NoError(t, err)
			key, _ := dbAuthKey(t, repo, client.ID)
			callers[name] = logisticsSitesCaller{client.ID, key}
		}
	}
	snapshot := dbAuthSnapshot(t, repo, time.Minute, 2*time.Minute)
	sites := service.NewLogisticsSites(repository.NewLogisticsSitesRepository(pool), database.NewTxManager(pool), snapshot, time.Now)
	server := httptest.NewServer(webserver.New(dbAuthOptions(snapshot, time.Now, webserver.LogisticsSitesRoutes(sites))).Handler())
	t.Cleanup(server.Close)
	return logisticsSitesAPI{server: server, pool: pool, callers: callers}
}

type logisticsSitesReply struct {
	status int
	header http.Header
	body   []byte
}

func (api logisticsSitesAPI) request(t *testing.T, caller, method, path, tag, body string) logisticsSitesReply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, api.server.URL+path, strings.NewReader(body))
	require.NoError(t, err)
	if caller != "" {
		identity, known := api.callers[caller]
		require.True(t, known, "unknown test caller %q", caller)
		req.Header.Set("X-API-Key", identity.key)
	}
	if tag != "" {
		req.Header.Set("If-Match", tag)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := api.server.Client().Do(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, resp.Body.Close()) }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return logisticsSitesReply{resp.StatusCode, resp.Header, data}
}

type logisticsSiteDocument struct {
	Code          string                   `json:"code"`
	Unlocode      *string                  `json:"unlocode"`
	Name          string                   `json:"name"`
	Kind          entity.LogisticsSiteKind `json:"kind"`
	Latitude      float64                  `json:"latitude"`
	Longitude     float64                  `json:"longitude"`
	OwnerClientID *uuid.UUID               `json:"owner_client_id"`
	Version       int32                    `json:"version"`
	CreatedAt     time.Time                `json:"created_at"`
	UpdatedAt     time.Time                `json:"updated_at"`
	CreatedBy     uuid.UUID                `json:"created_by"`
	UpdatedBy     uuid.UUID                `json:"updated_by"`
	DeactivatedAt *time.Time               `json:"deactivated_at"`
	DeactivatedBy *uuid.UUID               `json:"deactivated_by"`
}

type logisticsSitesPageDocument struct {
	Data       []logisticsSiteDocument `json:"data"`
	NextCursor json.RawMessage         `json:"next_cursor"`
}

func (page logisticsSitesPageDocument) codes() []string {
	codes := make([]string, 0, len(page.Data))
	for _, site := range page.Data {
		codes = append(codes, site.Code)
	}
	return codes
}

func logisticsSitesJSON[T any](t *testing.T, reply logisticsSitesReply, status int, mediaType string) T {
	t.Helper()
	require.Equal(t, status, reply.status, "%s", reply.body)
	require.Equal(t, mediaType, reply.header.Get("Content-Type"))
	var result T
	require.NoError(t, json.Unmarshal(reply.body, &result))
	return result
}

// Strip only the request ID after checking it against the response header.
func logisticsSitesProblem(t *testing.T, reply logisticsSitesReply, status int, code string) map[string]json.RawMessage {
	t.Helper()
	problem := logisticsSitesJSON[map[string]json.RawMessage](t, reply, status, "application/problem+json")
	assert.Equal(t, fmt.Sprintf("%q", code), string(problem["code"]))
	assert.Equal(t, fmt.Sprint(status), string(problem["status"]))
	requestID := reply.header.Get("X-Request-ID")
	require.NotEmpty(t, requestID)
	assert.Equal(t, fmt.Sprintf("%q", requestID), string(problem["request_id"]))
	delete(problem, "request_id")
	return problem
}

func logisticsSitesFieldErrors(t *testing.T, reply logisticsSitesReply, wantFields ...string) {
	t.Helper()
	problem := logisticsSitesProblem(t, reply, 422, "validation.failed")
	var fields []apperr.FieldError
	require.NoError(t, json.Unmarshal(problem["errors"], &fields))
	var names []string
	for _, field := range fields {
		assert.NotEmpty(t, field.Message, "%s", field.Field)
		names = append(names, field.Field)
	}
	assert.ElementsMatch(t, wantFields, names)
}

func (api logisticsSitesAPI) catalogKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	require.NoError(t, api.pool.QueryRow(t.Context(), "SELECT array_agg(code ORDER BY code) FROM logistics_sites").Scan(&keys))
	return keys
}

func (api logisticsSitesAPI) storedRow(t *testing.T, code string) string {
	t.Helper()
	var row string
	require.NoError(t, api.pool.QueryRow(t.Context(), "SELECT to_jsonb(p)::text FROM logistics_sites p WHERE code = $1", code).Scan(&row))
	return row
}

func (api logisticsSitesAPI) createBody(code, name, kind, owner string) string {
	if owner == "" {
		return fmt.Sprintf(`{"code":%q,"name":%q,"kind":%q,"latitude":-23.930001,"longitude":-46.340001}`, code, name, kind)
	}
	return fmt.Sprintf(`{"code":%q,"name":%q,"kind":%q,"latitude":-23.930001,"longitude":-46.340001,"owner_client_id":%q}`,
		code, name, kind, api.callers[owner].id.String())
}

func (api logisticsSitesAPI) createWarehouse(t *testing.T) logisticsSiteDocument {
	t.Helper()
	reply := api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", api.createBody("ACME-WH01", "Acme Warehouse", "warehouse", "owner"))
	return logisticsSitesJSON[logisticsSiteDocument](t, reply, 201, "application/json")
}

func TestLogisticsSitesRoutesAuthorizeBeforeDecodingOrCheckingVersions(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	for _, route := range []struct {
		method, suffix string
	}{
		{http.MethodGet, ""}, {http.MethodGet, "/BRSSZ"}, {http.MethodPost, ""},
		{http.MethodPatch, "/BRSSZ"}, {http.MethodPost, "/BRSSZ/deactivate"}, {http.MethodPost, "/BRSSZ/reactivate"},
	} {
		t.Run(route.method+" "+route.suffix, func(t *testing.T) {
			reply := api.request(t, "", route.method, logisticsSitesPath+route.suffix, "", "null")
			logisticsSitesProblem(t, reply, 401, "auth.unauthenticated")
			assert.Equal(t, `ApiKey realm="gofloat"`, reply.header.Get("WWW-Authenticate"))
			if route.method == http.MethodGet {
				return
			}
			for _, caller := range []string{"owner", "operator", "tracker"} {
				t.Run(caller, func(t *testing.T) {
					reply := api.request(t, caller, route.method, logisticsSitesPath+route.suffix, "", "null")
					logisticsSitesProblem(t, reply, 403, "auth.forbidden")
				})
			}
		})
	}
}

func TestLogisticsSitesPagesFilterBeforeApplyingTheLimitAndCursor(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	for _, site := range []struct {
		code, kind, owner string
		active            bool
	}{
		{"XFAAA", "warehouse", "owner", true}, {"XFABB", "warehouse", "other", true},
		{"XFACC", "warehouse", "", false}, {"XFADD", "airport", "owner", true},
		{"XFAEE", "warehouse", "", true}, {"XFAFF", "warehouse", "other", false},
		{"XFAGG", "warehouse", "owner", true},
	} {
		reply := api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", api.createBody(site.code, "Page fixture "+site.code, site.kind, site.owner))
		logisticsSitesJSON[logisticsSiteDocument](t, reply, 201, "application/json")
		if !site.active {
			deactivated := api.request(t, "fleet", http.MethodPost, logisticsSitesPath+"/"+site.code+"/deactivate", reply.header.Get("ETag"), "")
			logisticsSitesJSON[logisticsSiteDocument](t, deactivated, 200, "application/json")
		}
	}
	for _, tc := range []struct {
		caller string
		want   [][]string
	}{
		{"owner", [][]string{{"XFAAA", "XFAEE"}, {"XFAGG"}}},
		{"other", [][]string{{"XFABB", "XFAEE"}}},
		{"tracker", [][]string{{"XFAAA", "XFABB"}, {"XFAEE", "XFAGG"}}},
	} {
		t.Run(tc.caller, func(t *testing.T) {
			path := logisticsSitesPath + "?kind=warehouse&limit=2"
			next := path
			for i, want := range tc.want {
				reply := api.request(t, tc.caller, http.MethodGet, next, "", "")
				page := logisticsSitesJSON[logisticsSitesPageDocument](t, reply, 200, "application/json")
				assert.Equal(t, "no-store", reply.header.Get("Cache-Control"))
				assert.Equal(t, want, page.codes())
				if i == len(tc.want)-1 {
					assert.Equal(t, "null", string(page.NextCursor))
					break
				}
				next = path + "&cursor=" + page.cursor(t)
			}
		})
	}
	first := logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, "owner", http.MethodGet, logisticsSitesPath+"?kind=warehouse&limit=1", "", ""), 200, "application/json")
	assert.Equal(t, []string{"XFAAA"}, first.codes())
	path := logisticsSitesPath + "?kind=warehouse&include_inactive=true&cursor=" + first.cursor(t)
	reused := logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, "other", http.MethodGet, path, "", ""), 200, "application/json")
	assert.Equal(t, []string{"XFABB", "XFACC", "XFAEE", "XFAFF"}, reused.codes())
	assert.Equal(t, "null", string(reused.NextCursor))
}

func (page logisticsSitesPageDocument) cursor(t *testing.T) string {
	t.Helper()
	var cursor string
	require.NoError(t, json.Unmarshal(page.NextCursor, &cursor))
	require.NotEmpty(t, cursor, "expected a continuation")
	return url.QueryEscape(cursor)
}

func TestLogisticsSitesReadsValidateQueryValuesAndHonorPageSizeBounds(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	created := api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", api.createBody("ZZZZZ", "New Port", "seaport", ""))
	logisticsSitesJSON[logisticsSiteDocument](t, created, 201, "application/json")

	want := strings.Fields("AUMEL BEANR BRSSZ CAVAN CNSHA CNYTN DEHAM ESVLC GBFXT HKHKG INNSA JPYOK KRPUS MAPTM MYTPP NLRTM SGSIN USLAX USNYC ZADUR")
	first := logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, "owner", http.MethodGet, logisticsSitesPath, "", ""), 200, "application/json")
	assert.Equal(t, want, first.codes())
	last := logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, "owner", http.MethodGet, logisticsSitesPath+"?cursor="+first.cursor(t), "", ""), 200, "application/json")
	assert.Equal(t, []string{"ZZZZZ"}, last.codes())
	assert.Equal(t, "null", string(last.NextCursor))
	owner, actor := api.callers["owner"].id, api.callers["fleet"].id
	_, err := api.pool.Exec(t.Context(), `
		INSERT INTO logistics_sites (code, name, kind, latitude, longitude, owner_client_id, created_by, updated_by)
		SELECT 'ZZZ-WH' || lpad(n::text, 3, '0'), 'Page warehouse ' || n, 'warehouse', 0, 0, $1, $2, $2
		FROM generate_series(1, 80) AS n
	`, owner, actor)
	require.NoError(t, err)
	for i := 1; i <= 80; i++ {
		want = append(want, fmt.Sprintf("ZZZ-WH%03d", i))
	}
	maxPath := logisticsSitesPath + "?limit=100"
	maximum := logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, "owner", http.MethodGet, maxPath, "", ""), 200, "application/json")
	assert.Equal(t, want, maximum.codes())
	last = logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, "owner", http.MethodGet, maxPath+"&cursor="+maximum.cursor(t), "", ""), 200, "application/json")
	assert.Equal(t, []string{"ZZZZZ"}, last.codes())
	assert.Equal(t, "null", string(last.NextCursor))

	for _, tc := range []struct{ suffix, field string }{
		{"?limit=0", "limit"}, {"?limit=-1", "limit"}, {"?limit=101", "limit"}, {"?limit=1.5", "limit"}, {"?limit=", "limit"},
		{"?limit=1&limit=2", "limit"}, {"?kind=port", "kind"}, {"?kind=", "kind"},
		{"?cursor=%21", "cursor"}, {"?cursor=", "cursor"}, {"?cursor=QlJTU1p", "cursor"},
		{"?include_inactive=maybe", "include_inactive"}, {"/BRSSZ?include_inactive=1", "include_inactive"},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			logisticsSitesFieldErrors(t, api.request(t, "owner", http.MethodGet, logisticsSitesPath+tc.suffix, "", ""), tc.field)
		})
	}
}

func TestLogisticsSitesCreateReturnsTheStoredLogisticsSiteAndAdministratorAttribution(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	name := strings.Repeat("港", 200)
	body := api.createBody("ACME-WH01", name, "warehouse", "owner")
	reply := api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", body)
	got := logisticsSitesJSON[logisticsSiteDocument](t, reply, 201, "application/json")
	assert.Equal(t, logisticsSitesPath+"/ACME-WH01", reply.header.Get("Location"))
	assert.Equal(t, `"1"`, reply.header.Get("ETag"))
	owner, actor := api.callers["owner"].id, api.callers["fleet"].id
	assert.Equal(t, logisticsSiteDocument{
		Code: "ACME-WH01", Name: name, Kind: entity.LogisticsSiteKindWarehouse,
		Latitude: -23.930001, Longitude: -46.340001, OwnerClientID: &owner, Version: 1,
		CreatedAt: got.CreatedAt, UpdatedAt: got.CreatedAt, CreatedBy: actor, UpdatedBy: actor,
	}, got)
	assert.False(t, got.CreatedAt.IsZero())
	detail := api.request(t, "owner", http.MethodGet, reply.header.Get("Location"), "", "")
	assert.Equal(t, got, logisticsSitesJSON[logisticsSiteDocument](t, detail, 200, "application/json"))
}

func TestLogisticsSitesCreateAcceptsIdentifierAndCoordinateBoundaries(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	for _, tc := range []struct {
		code, kind, owner, extra string
		lat, long                float64
		wantUnlocode             string
	}{
		{"ABC", "warehouse", "owner", "", -90, -180, ""},
		{"ABCDEFGHIJKLMNOP", "depot", "owner", `,"unlocode":"USZZ2"`, 90, 180, "USZZ2"},
		{"USZZ3", "airport", "", "", 0, 0, "USZZ3"},
		{"USZZ4", "terminal", "", `,"owner_client_id":null,"unlocode":"USZZ4"`, 1.234567, -1.234567, "USZZ4"},
		{"USZZ9", "seaport", "", `,"unlocode":null`, 5, 6, "USZZ9"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			body := fmt.Sprintf(`{"code":%q,"name":%q,"kind":%q,"latitude":%g,"longitude":%g%s}`,
				tc.code, "Valid "+tc.code, tc.kind, tc.lat, tc.long, tc.extra)
			if tc.owner != "" {
				body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"owner_client_id":%q}`, api.callers[tc.owner].id.String())
			}
			reply := api.request(t, "fleet", http.MethodPost, logisticsSitesPath, "", body)
			got := logisticsSitesJSON[logisticsSiteDocument](t, reply, 201, "application/json")
			assert.Equal(t, tc.code, got.Code)
			assert.Equal(t, entity.LogisticsSiteKind(tc.kind), got.Kind)
			assert.Equal(t, tc.lat, got.Latitude)
			assert.Equal(t, tc.long, got.Longitude)
			if tc.wantUnlocode == "" {
				assert.Nil(t, got.Unlocode)
			} else {
				assert.Equal(t, &tc.wantUnlocode, got.Unlocode)
			}
			if tc.owner == "" {
				assert.Nil(t, got.OwnerClientID)
			} else {
				owner := api.callers[tc.owner].id
				assert.Equal(t, &owner, got.OwnerClientID)
			}
		})
	}
}

func TestLogisticsSitesReadsUseTheSeededDemoWarehouseOwner(t *testing.T) {
	api := newLogisticsSitesAPI(t, true)
	ownerID := uuid.MustParse("019af0d0-0000-7000-8000-000000000003")
	for _, tc := range []struct {
		caller  string
		visible bool
	}{
		{"demo-operator", true}, {"demo-tracker", true}, {"demo-viewer", false}, {"operator", false},
	} {
		t.Run(tc.caller, func(t *testing.T) {
			page := logisticsSitesJSON[logisticsSitesPageDocument](t, api.request(t, tc.caller, http.MethodGet, logisticsSitesPath+"?kind=warehouse", "", ""), 200, "application/json")
			detail := api.request(t, tc.caller, http.MethodGet, logisticsSitesPath+"/DEMO-WH01", "", "")
			if !tc.visible {
				assert.Equal(t, []logisticsSiteDocument{}, page.Data)
				logisticsSitesProblem(t, detail, 404, "logistics_site.not_found")
				return
			}
			warehouse := logisticsSitesJSON[logisticsSiteDocument](t, detail, 200, "application/json")
			assert.Equal(t, []logisticsSiteDocument{warehouse}, page.Data)
			assert.Equal(t, "DEMO-WH01", warehouse.Code)
			assert.Equal(t, "Demo Warehouse", warehouse.Name)
			assert.Equal(t, &ownerID, warehouse.OwnerClientID)
			assert.Equal(t, ownerID, warehouse.CreatedBy)
			assert.Equal(t, entity.LogisticsSiteKindWarehouse, warehouse.Kind)
			assert.Equal(t, -23.930, warehouse.Latitude)
			assert.Equal(t, -46.340, warehouse.Longitude)
			assert.Equal(t, `"1"`, detail.header.Get("ETag"))
		})
	}
}

func TestLogisticsSitesDetailExposesCoordinatesAndVersionsOnlyForVisibleLogisticsSites(t *testing.T) {
	api := newLogisticsSitesAPI(t, false)
	created := api.createWarehouse(t)
	path := logisticsSitesPath + "/" + created.Code
	santos := api.request(t, "other", http.MethodGet, logisticsSitesPath+"/BRSSZ", "", "")
	port := logisticsSitesJSON[logisticsSiteDocument](t, santos, 200, "application/json")
	assert.Equal(t, "BRSSZ", port.Code)
	assert.Equal(t, "Santos", port.Name)
	assert.Equal(t, -23.959, port.Latitude)
	assert.Equal(t, -46.308, port.Longitude)
	assert.Equal(t, `"1"`, santos.header.Get("ETag"))
	assert.Equal(t, "no-store", santos.header.Get("Cache-Control"))

	for _, active := range []bool{true, false} {
		want, tag := created, `"1"`
		if !active {
			reply := api.request(t, "fleet", http.MethodPost, path+"/deactivate", tag, "")
			want = logisticsSitesJSON[logisticsSiteDocument](t, reply, 200, "application/json")
			tag = `"2"`
		}
		for _, query := range []string{"", "?include_inactive=false", "?include_inactive=true"} {
			for _, caller := range []string{"owner", "other", "tracker"} {
				t.Run(fmt.Sprintf("active=%t/%s/%s", active, caller, query), func(t *testing.T) {
					reply := api.request(t, caller, http.MethodGet, path+query, "", "")
					if caller != "other" && (active || query == "?include_inactive=true") {
						assert.Equal(t, want, logisticsSitesJSON[logisticsSiteDocument](t, reply, 200, "application/json"))
						assert.Equal(t, tag, reply.header.Get("ETag"))
						return
					}
					unknown := api.request(t, caller, http.MethodGet, logisticsSitesPath+"/UNKNOWN"+query, "", "")
					assert.Equal(t, logisticsSitesProblem(t, unknown, 404, "logistics_site.not_found"), logisticsSitesProblem(t, reply, 404, "logistics_site.not_found"))
					assert.Empty(t, reply.header.Get("ETag"))
					assert.Equal(t, "no-store", reply.header.Get("Cache-Control"))
				})
			}
		}
	}
}
