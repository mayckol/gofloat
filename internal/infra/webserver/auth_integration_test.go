//go:build integration

package webserver_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/lifecycle"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/testdb"
)

// dbAuthInterval is the refresh interval of the tests that watch reloads happen.
const dbAuthInterval = 200 * time.Millisecond

// dbAuthClient stores an active client called name with role.
func dbAuthClient(t *testing.T, repo *repository.APIAccessRepository, name string, role entity.Role) database.APIClient {
	t.Helper()
	client, err := repo.CreateClient(t.Context(), uuid.Must(uuid.NewV7()), name, string(role))
	require.NoError(t, err)
	return client
}

// dbAuthKey stores a new live key of clientID, valid for an hour, and returns its text and its row.
func dbAuthKey(t *testing.T, repo *repository.APIAccessRepository, clientID uuid.UUID) (string, database.APIKey) {
	t.Helper()
	raw, key, err := entity.GenerateKey("live")
	require.NoError(t, err)
	now := time.Now()
	row, err := repo.CreateKey(t.Context(), database.NewAPIKey{
		KeyID:      key.KeyID,
		Env:        key.Env,
		ClientID:   clientID,
		SecretHash: sha256.Sum256(key.Secret[:]),
		CreatedAt:  now.Add(-time.Minute),
		ExpiresAt:  now.Add(time.Hour),
	})
	require.NoError(t, err)
	return raw, row
}

// dbAuthSecret is the secret part of a key's text, without its checksum.
func dbAuthSecret(raw string) string {
	return raw[strings.LastIndex(raw, "_")+1 : len(raw)-6]
}

// dbAuthSnapshot runs a snapshot of repo until the test ends and waits for its first load.
func dbAuthSnapshot(t *testing.T, repo database.KeySnapshotRepository, interval, maxAge time.Duration) *database.KeySnapshot {
	t.Helper()
	snapshot := database.NewKeySnapshot(repo, database.KeySnapshotOptions{Interval: interval, MaxAge: maxAge, Logger: zap.NewNop()})
	dbAuthRun(t, snapshot)
	return snapshot
}

// dbAuthRun runs snapshot until the test ends and waits for its first load.
func dbAuthRun(t *testing.T, snapshot *database.KeySnapshot) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- snapshot.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done, "Run at stop")
	})
	dbAuthWaitForLoad(t, snapshot)
}

func dbAuthWaitForLoad(t *testing.T, snapshot *database.KeySnapshot) {
	t.Helper()
	require.Eventually(t, func() bool { return snapshot.ReadyCheck(context.Background()) == nil }, 5*time.Second,
		10*time.Millisecond, "the first load never succeeded")
}

// dbAuthRoutes is a route viewers may read, the way production routes are guarded.
func dbAuthRoutes(r chi.Router) {
	r.With(middleware.Require(entity.PermVesselsRead)).Get("/vessels", okRoute)
}

// dbAuthOptions are testOptions with the real API-key authenticator over store, at the time now gives.
func dbAuthOptions(store entity.KeyStore, now func() time.Time, routes func(r chi.Router)) webserver.Options {
	opts := testOptions(routes)
	opts.Authenticator = middleware.NewAPIKeyAuthenticator(store, now)
	return opts
}

// dbAuthServe sends key to the read route through the whole router and returns the answer.
func dbAuthServe(srv *webserver.Server, key string) *httptest.ResponseRecorder {
	rec, _ := serveRequest(srv, zapcore.WarnLevel, authRequest(http.MethodGet, "/api/v1/vessels", key))
	return rec
}

// dbAuthEventuallyStatus fails unless key gets want within two refresh intervals.
func dbAuthEventuallyStatus(t *testing.T, srv *webserver.Server, key string, want int, what string) {
	t.Helper()
	require.Eventually(t, func() bool { return dbAuthServe(srv, key).Code == want }, 2*dbAuthInterval, 10*time.Millisecond,
		"%s: no %d within two intervals", what, want)
}

// dbAuthQueryLog is a pgx tracer that records the SQL of every query the pool sends.
type dbAuthQueryLog struct {
	mu   sync.Mutex
	sqls []string
}

func (l *dbAuthQueryLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sqls = append(l.sqls, data.SQL)
	return ctx
}

func (*dbAuthQueryLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// counts returns how many queries were snapshot reloads, and the first line of every other one.
func (l *dbAuthQueryLog) counts() (reloads int, others []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, sql := range l.sqls {
		if strings.HasPrefix(sql, "-- name: ListLiveAPIKeys ") {
			reloads++
			continue
		}
		first, _, _ := strings.Cut(sql, "\n")
		others = append(others, first)
	}
	return reloads, others
}

// dbAuthTracedPool opens a pool on url whose queries the returned log records.
func dbAuthTracedPool(t *testing.T, url string) (*pgxpool.Pool, *dbAuthQueryLog) {
	t.Helper()
	config, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	queries := &dbAuthQueryLog{}
	config.ConnConfig.Tracer = queries
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, queries
}

// dbAuthLifecycle runs a server, the snapshot as a task and the closers the api registers, in the
// api's order: the postgres closer first, then the final last_used_at write, so the write runs
// before the pool closes. It returns the server's base URL and a stop that returns Run's result.
func dbAuthLifecycle(t *testing.T, pool *pgxpool.Pool, snapshot *database.KeySnapshot) (string, func() error) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	opts := dbAuthOptions(snapshot, time.Now, dbAuthRoutes)
	opts.Listener = listener
	lc := lifecycle.New(lifecycle.Deadlines{Drain: 2 * time.Second, Grace: time.Second, Closers: 2 * time.Second})
	lc.AddServer(webserver.New(opts))
	lc.AddTask("auth keys", snapshot.Run)
	lc.AddCloser("postgres", func(context.Context) error {
		pool.Close()
		return nil
	})
	lc.AddCloser("last_used_at", snapshot.FlushLastUsed)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lc.Run(ctx) }()
	stop := sync.OnceValue(func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("Run did not return within 10 s of the stop")
		}
	})
	t.Cleanup(func() { _ = stop() })
	dbAuthWaitForLoad(t, snapshot)
	return "http://" + listener.Addr().String(), stop
}

// dbAuthGet sends key to the read route of the server at baseURL and returns the status.
func dbAuthGet(t *testing.T, baseURL, key string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/api/v1/vessels", nil)
	require.NoError(t, err)
	req.Header.Set("X-API-Key", key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

// TC-21: the uses of one tick go out in one UPDATE with the latest time, and touch nothing else.
func TestUsesOfOneTickAreWrittenInOneUpdateWithTheLastTimeAndUpdatedAtUnchanged(t *testing.T) {
	checkPool, url := testdb.New(t)
	checkRepo := repository.NewAPIAccessRepository(checkPool)
	client := dbAuthClient(t, checkRepo, "acme", entity.RoleViewer)
	keyA, rowA := dbAuthKey(t, checkRepo, client.ID)
	_, rowB := dbAuthKey(t, checkRepo, client.ID)
	pool, queries := dbAuthTracedPool(t, url)
	snapshot := database.NewKeySnapshot(repository.NewAPIAccessRepository(pool), database.KeySnapshotOptions{
		Interval: dbAuthInterval, MaxAge: time.Minute, Logger: zap.NewNop(),
	})
	baseURL, stop := dbAuthLifecycle(t, pool, snapshot)

	var lastSent time.Time
	for range 50 {
		lastSent = time.Now()
		require.Equal(t, http.StatusOK, dbAuthGet(t, baseURL, keyA))
	}
	lastAnswered := time.Now()

	var key database.APIKey
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var err error
		key, err = checkRepo.KeyByID(t.Context(), rowA.KeyID)
		require.NoError(c, err)
		require.NotNil(c, key.LastUsedAt, "last_used_at of key A")
		assert.False(c, key.LastUsedAt.Before(lastSent.Truncate(time.Microsecond)),
			"last_used_at %s is before the last request %s", key.LastUsedAt, lastSent)
	}, 5*time.Second, 10*time.Millisecond)
	reloads, others := queries.counts()
	assert.False(t, key.LastUsedAt.After(lastAnswered), "last_used_at %s is after the last answer %s", key.LastUsedAt, lastAnswered)
	assert.Equal(t, rowA.UpdatedAt, key.UpdatedAt, "updated_at of key A changed")
	// Every tick reloads before it writes and the first load writes nothing, so one UPDATE per tick
	// at most means fewer UPDATEs than reloads.
	assert.Less(t, len(others), reloads, "queries other than reloads: %v", others)
	for _, sql := range others {
		assert.Equal(t, "-- name: MarkAPIKeysUsed :exec", sql)
	}
	unused, err := checkRepo.KeyByID(t.Context(), rowB.KeyID)
	require.NoError(t, err)
	assert.Nil(t, unused.LastUsedAt, "last_used_at of the unused key B")
	require.NoError(t, stop())
}

// TC-22: a use no tick has written yet reaches the database at stop, before the pool closes.
func TestAUseAfterTheLastTickIsWrittenWhenTheLifecycleStops(t *testing.T) {
	checkPool, url := testdb.New(t)
	checkRepo := repository.NewAPIAccessRepository(checkPool)
	client := dbAuthClient(t, checkRepo, "acme", entity.RoleViewer)
	key, row := dbAuthKey(t, checkRepo, client.ID)
	pool, _ := dbAuthTracedPool(t, url)
	// No tick comes within the test: only the write at stop can store the use.
	snapshot := database.NewKeySnapshot(repository.NewAPIAccessRepository(pool), database.KeySnapshotOptions{
		Interval: time.Minute, MaxAge: 2 * time.Minute, Logger: zap.NewNop(),
	})
	baseURL, stop := dbAuthLifecycle(t, pool, snapshot)
	sent := time.Now()
	require.Equal(t, http.StatusOK, dbAuthGet(t, baseURL, key))
	answered := time.Now()
	before, err := checkRepo.KeyByID(t.Context(), row.KeyID)
	require.NoError(t, err)
	require.Nil(t, before.LastUsedAt, "last_used_at was written before the stop")

	require.NoError(t, stop())

	after, err := checkRepo.KeyByID(t.Context(), row.KeyID)
	require.NoError(t, err)
	require.NotNil(t, after.LastUsedAt, "the use was lost at stop")
	assert.False(t, after.LastUsedAt.Before(sent.Truncate(time.Microsecond)), "last_used_at %s before the request %s", after.LastUsedAt, sent)
	assert.False(t, after.LastUsedAt.After(answered), "last_used_at %s after the answer %s", after.LastUsedAt, answered)
}

// TC-27: creating, revoking and disabling take effect within two refresh intervals, with no restart.
func TestKeyChangesTakeEffectWithinTwoRefreshIntervals(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	acme := dbAuthClient(t, repo, "acme", entity.RoleOperator)
	gone := dbAuthClient(t, repo, "gone", entity.RoleViewer)
	revokedKey, revokedRow := dbAuthKey(t, repo, acme.ID)
	goneKey, _ := dbAuthKey(t, repo, gone.ID)
	snapshot := dbAuthSnapshot(t, repo, dbAuthInterval, time.Minute)
	srv := webserver.New(dbAuthOptions(snapshot, time.Now, dbAuthRoutes))
	require.Equal(t, http.StatusOK, dbAuthServe(srv, revokedKey).Code, "the key to revoke before its revocation")
	require.Equal(t, http.StatusOK, dbAuthServe(srv, goneKey).Code, "the key of the client to disable before it is disabled")

	newKey, _ := dbAuthKey(t, repo, acme.ID)
	dbAuthEventuallyStatus(t, srv, newKey, http.StatusOK, "a new key")

	_, _, err := repo.RevokeKey(t.Context(), revokedRow.KeyID, "alice")
	require.NoError(t, err)
	dbAuthEventuallyStatus(t, srv, revokedKey, http.StatusUnauthorized, "a revoked key")
	assert.Equal(t, http.StatusUnauthorized, dbAuthServe(srv, revokedKey).Code, "a revoked key on retry")

	_, _, err = repo.DisableClient(t.Context(), gone.Name, "alice")
	require.NoError(t, err)
	dbAuthEventuallyStatus(t, srv, goneKey, http.StatusUnauthorized, "the key of a disabled client")
	assert.Equal(t, http.StatusOK, dbAuthServe(srv, newKey).Code, "the new key after the other changes")
}

// TC-28: expiry is checked on every request from the stored expires_at, not only at reload.
func TestAKeyStopsWorkingAtItsStoredExpiryWithNoReload(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	client := dbAuthClient(t, repo, "acme", entity.RoleViewer)
	key, row := dbAuthKey(t, repo, client.ID)
	var expiresAt time.Time
	require.NoError(t, pool.QueryRow(t.Context(),
		"UPDATE api_keys SET expires_at = now() + interval '1 second' WHERE key_id = $1 RETURNING expires_at",
		row.KeyID).Scan(&expiresAt))
	snapshot := dbAuthSnapshot(t, repo, time.Minute, 2*time.Minute)
	// The authenticator's clock is set around the stored expiry; the snapshot loads once, within that second.
	var now time.Time
	srv := webserver.New(dbAuthOptions(snapshot, func() time.Time { return now }, dbAuthRoutes))
	tests := []struct {
		name       string
		at         time.Duration // from expires_at
		wantStatus int
	}{
		{name: "1 ns before expires_at", at: -time.Nanosecond, wantStatus: http.StatusOK},
		{name: "at expires_at", at: 0, wantStatus: http.StatusUnauthorized},
		{name: "1 s after expires_at", at: time.Second, wantStatus: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		now = expiresAt.Add(tt.at)

		assert.Equal(t, tt.wantStatus, dbAuthServe(srv, key).Code, tt.name)
	}
}

// TC-29: the role stored for a client is what Require judges, and the access line names the caller.
func TestTheStoredRoleDecidesAccessAndTheAccessLineNamesTheCallerButNeverTheSecret(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	viewer := dbAuthClient(t, repo, "harbour-viewer", entity.RoleViewer)
	admin := dbAuthClient(t, repo, "harbour-admin", entity.RoleAdmin)
	viewerKey, _ := dbAuthKey(t, repo, viewer.ID)
	adminKey, adminRow := dbAuthKey(t, repo, admin.ID)
	snapshot := dbAuthSnapshot(t, repo, time.Minute, 2*time.Minute)
	var seen entity.Principal
	srv := webserver.New(dbAuthOptions(snapshot, time.Now, func(r chi.Router) {
		r.With(middleware.Require(entity.PermVesselsWrite)).Post("/vessels", func(w http.ResponseWriter, r *http.Request) {
			seen, _ = entity.PrincipalFrom(r.Context())
			okRoute(w, r)
		})
	}))

	forbidden, viewerLogs := serveRequest(srv, zapcore.DebugLevel, authRequest(http.MethodPost, "/api/v1/vessels", viewerKey))
	allowed, adminLogs := serveRequest(srv, zapcore.DebugLevel, authRequest(http.MethodPost, "/api/v1/vessels", adminKey))

	require.Equal(t, http.StatusForbidden, forbidden.Code, "viewer: %s", forbidden.Body)
	assert.Equal(t, "auth.forbidden", decodeProblem(t, forbidden)["code"])
	require.Equal(t, http.StatusOK, allowed.Code, "admin: %s", allowed.Body)
	assert.Equal(t, entity.Principal{
		Kind:                entity.PrincipalClient,
		ID:                  admin.ID,
		Name:                "harbour-admin",
		Role:                entity.RoleAdmin,
		CredentialID:        adminRow.KeyID,
		CredentialExpiresAt: adminRow.ExpiresAt,
	}, seen)
	access := adminLogs.FilterMessage("request").All()
	require.Len(t, access, 1)
	fields := access[0].ContextMap()
	assert.Equal(t, []any{"harbour-admin", "admin", adminRow.KeyID},
		[]any{fields["client"], fields["role"], fields["key_id"]}, "client, role and key_id of the access line")
	for key, logs := range map[string]*observer.ObservedLogs{viewerKey: viewerLogs, adminKey: adminLogs} {
		for _, line := range logs.All() {
			assert.NotContains(t, fmt.Sprintf("%s %v", line.Message, line.ContextMap()), dbAuthSecret(key))
		}
	}
}

// dbAuthCountingStore counts the lookups that reach the store it wraps.
type dbAuthCountingStore struct {
	entity.KeyStore
	lookups atomic.Int64
}

func (s *dbAuthCountingStore) Lookup(keyID string) (entity.KeyRecord, bool, error) {
	s.lookups.Add(1)
	return s.KeyStore.Lookup(keyID)
}

// TC-30: unknown keys never reach the database, and a wrong checksum never reaches the store.
func TestRandomKeysSendNoQueryButTheReloadsAndAWrongChecksumIsNeverLookedUp(t *testing.T) {
	_, url := testdb.New(t)
	pool, queries := dbAuthTracedPool(t, url)
	started := time.Now()
	snapshot := dbAuthSnapshot(t, repository.NewAPIAccessRepository(pool), dbAuthInterval, time.Minute)
	store := &dbAuthCountingStore{KeyStore: snapshot}
	srv := webserver.New(dbAuthOptions(store, time.Now, dbAuthRoutes))

	for i := range 1000 {
		key, _, err := entity.GenerateKey("live")
		require.NoError(t, err)
		require.Equal(t, http.StatusUnauthorized, dbAuthServe(srv, key).Code, "random key %d", i)
	}
	key, _, err := entity.GenerateKey("live")
	require.NoError(t, err)
	wrongChecksum := key[:len(key)-6] + "000000"
	require.Equal(t, http.StatusUnauthorized, dbAuthServe(srv, wrongChecksum).Code, "wrong checksum")
	// A tick that starts after the requests writes whatever they left pending.
	reloadsAfterRequests, _ := queries.counts()
	require.Eventually(t, func() bool {
		reloads, _ := queries.counts()
		return reloads > reloadsAfterRequests
	}, 5*time.Second, 10*time.Millisecond, "no reload after the requests")
	elapsed := time.Since(started)

	assert.Equal(t, int64(1000), store.lookups.Load(), "lookups: one per random key, none for the wrong checksum")
	reloads, others := queries.counts()
	assert.Empty(t, others, "queries other than reloads")
	assert.LessOrEqual(t, reloads, int(elapsed/dbAuthInterval)+1, "reloads in %s", elapsed)
}

// dbAuthFailedReloads counts the reloads of the repository it wraps that failed.
type dbAuthFailedReloads struct {
	database.KeySnapshotRepository
	failed atomic.Int64
}

func (r *dbAuthFailedReloads) ListLiveKeys(ctx context.Context) ([]database.LiveKey, error) {
	keys, err := r.KeySnapshotRepository.ListLiveKeys(ctx)
	if err != nil {
		r.failed.Add(1)
	}
	return keys, err
}

// TC-31: a database outage leaves authentication to the snapshot until it is too old, and the
// replica recovers by itself once the database is back. The snapshot's clock stands still until
// the test moves it, so the time Docker takes to stop Postgres never ages the snapshot.
func TestAuthOutlivesAPostgresOutageUntilTheMaxAgeAndRecoversAfterIt(t *testing.T) {
	db := testdb.NewStoppable(t)
	pool, err := pgxpool.New(t.Context(), db.URL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	repo := repository.NewAPIAccessRepository(pool)
	client := dbAuthClient(t, repo, "acme", entity.RoleViewer)
	validKey, validRow := dbAuthKey(t, repo, client.ID)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	reloads := &dbAuthFailedReloads{KeySnapshotRepository: repo}
	snapshot := database.NewKeySnapshot(reloads, database.KeySnapshotOptions{
		Interval: dbAuthInterval, MaxAge: 2 * time.Second, Logger: zap.NewNop(),
		Now: func() time.Time { return time.Unix(0, clock.Load()) },
	})
	dbAuthRun(t, snapshot)
	readiness := &webserver.Readiness{}
	readiness.Register("auth_keys", snapshot.ReadyCheck)
	opts := dbAuthOptions(snapshot, time.Now, dbAuthRoutes)
	opts.Readiness = readiness
	srv := webserver.New(opts)
	wrongSecret := entity.APIKey{Env: "live", KeyID: validRow.KeyID}.Encode()
	unknownKey, _, err := entity.GenerateKey("live")
	require.NoError(t, err)
	wrongChecksum := validKey[:len(validKey)-6] + "000000"

	db.Stop(t)
	require.Eventually(t, func() bool { return reloads.failed.Load() > 0 }, 5*time.Second, 10*time.Millisecond,
		"no reload failed with Postgres stopped")

	assert.Equal(t, http.StatusOK, dbAuthServe(srv, validKey).Code, "valid key with Postgres stopped")
	for name, key := range map[string]string{"wrong secret": wrongSecret, "unknown key": unknownKey, "wrong checksum": wrongChecksum} {
		assert.Equal(t, http.StatusUnauthorized, dbAuthServe(srv, key).Code, "%s with Postgres stopped", name)
	}

	clock.Add(int64(2*time.Second + time.Nanosecond))

	notReady, _ := serve(srv, zapcore.ErrorLevel, http.MethodGet, "/readyz")
	require.Equal(t, http.StatusServiceUnavailable, notReady.Code, "/readyz past the max age")
	assert.Equal(t, "Not ready: auth_keys.", decodeProblem(t, notReady)["detail"])
	unavailable := dbAuthServe(srv, validKey)
	require.Equal(t, http.StatusServiceUnavailable, unavailable.Code, "valid key past the max age")
	assert.Equal(t, "auth.unavailable", decodeProblem(t, unavailable)["code"])
	assert.Equal(t, "1", unavailable.Header().Get("Retry-After"))
	assert.Empty(t, unavailable.Header().Get("WWW-Authenticate"))
	assert.Equal(t, http.StatusUnauthorized, dbAuthServe(srv, wrongChecksum).Code, "wrong checksum past the max age")

	db.Start(t)

	assert.Eventually(t, func() bool {
		rec, _ := serve(srv, zapcore.ErrorLevel, http.MethodGet, "/readyz")
		return rec.Code == http.StatusOK && dbAuthServe(srv, validKey).Code == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "no recovery after Postgres started again")
}
