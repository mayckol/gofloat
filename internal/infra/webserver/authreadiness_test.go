package webserver_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

// authReadinessRepo serves live keys from memory; while isDown is set every list fails.
type authReadinessRepo struct {
	mu     sync.Mutex
	keys   []database.LiveKey
	isDown bool
}

func (r *authReadinessRepo) ListLiveKeys(context.Context) ([]database.LiveKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isDown {
		return nil, errors.New("database down")
	}
	return slices.Clone(r.keys), nil
}

func (*authReadinessRepo) MarkKeysUsed(context.Context, map[string]time.Time) error { return nil }

func (r *authReadinessRepo) setDown(isDown bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.isDown = isDown
}

// authReadinessKey makes an admin key valid for a day and the live row the snapshot loads for it.
func authReadinessKey(t *testing.T) (string, database.LiveKey) {
	t.Helper()
	raw, key, err := entity.GenerateKey("live")
	require.NoError(t, err)
	return raw, database.LiveKey{
		KeyID:      key.KeyID,
		Env:        key.Env,
		ClientID:   uuid.New(),
		ClientName: "acme",
		Role:       string(entity.RoleAdmin),
		SecretHash: sha256.Sum256(key.Secret[:]),
		ExpiresAt:  time.Now().Add(24 * time.Hour),
	}
}

// authReadinessAnswers sends /readyz and a request with key to an API route, and checks both
// answers against the expected status: 200, or 503 with the auth_keys problem on each side.
func authReadinessAnswers(t *testing.T, srv *webserver.Server, key string, wantStatus int, when string) {
	t.Helper()
	ready, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/readyz")
	api, _ := serveRequest(srv, zapcore.InfoLevel, authRequest(http.MethodGet, "/api/v1/ok", key))

	require.Equal(t, wantStatus, ready.Code, "/readyz %s: %s", when, ready.Body)
	require.Equal(t, wantStatus, api.Code, "valid key %s: %s", when, api.Body)
	if wantStatus == http.StatusOK {
		return
	}
	readyProblem, apiProblem := decodeProblem(t, ready), decodeProblem(t, api)
	assert.Equal(t, "Not ready: auth_keys.", readyProblem["detail"], "/readyz %s", when)
	assert.Equal(t, "auth.unavailable", apiProblem["code"], "valid key %s", when)
	assert.Equal(t, "1", api.Header().Get("Retry-After"), "valid key %s", when)
	assert.Empty(t, api.Header().Get("WWW-Authenticate"), "valid key %s", when)
}

// TC-14: /readyz and the authentication of a valid key read the same snapshot age, so they turn
// unavailable at the same nanosecond past the max age and recover at the same reload.
func TestReadinessAndAuthenticationAgreeOnTheSnapshotAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw, row := authReadinessKey(t)
		repo := &authReadinessRepo{keys: []database.LiveKey{row}}
		snapshot := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
			Interval: 10 * time.Second,
			MaxAge:   30 * time.Second,
			Logger:   zap.NewNop(),
		})
		readiness := &webserver.Readiness{}
		readiness.Register("auth_keys", snapshot.ReadyCheck)
		opts := testOptions(func(r chi.Router) { r.Get("/ok", okRoute) })
		opts.Readiness = readiness
		opts.Authenticator = middleware.NewAPIKeyAuthenticator(snapshot, time.Now)
		srv := webserver.New(opts)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() { done <- snapshot.Run(ctx) }()
		defer func() {
			cancel()
			require.NoError(t, <-done, "Run at stop")
		}()
		synctest.Wait()
		repo.setDown(true)

		// The reloads at 10, 20 and 30 s fail, so at 30 s the first load is exactly the max age old.
		time.Sleep(30 * time.Second)
		synctest.Wait()
		authReadinessAnswers(t, srv, raw, http.StatusOK, "at age = max")

		time.Sleep(time.Nanosecond)
		authReadinessAnswers(t, srv, raw, http.StatusServiceUnavailable, "at max + 1 ns")

		repo.setDown(false)
		time.Sleep(10*time.Second - time.Nanosecond)
		synctest.Wait()
		authReadinessAnswers(t, srv, raw, http.StatusOK, "after the reload at 40 s")
	})
}
