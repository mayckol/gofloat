package webserver_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
)

// authKeyStore is a KeyStore over a map. While isUnavailable is set it has no fresh list of keys.
type authKeyStore struct {
	records       map[string]entity.KeyRecord
	isUnavailable bool
}

func newAuthKeyStore() *authKeyStore {
	return &authKeyStore{records: map[string]entity.KeyRecord{}}
}

func (s *authKeyStore) Lookup(keyID string) (entity.KeyRecord, bool, error) {
	if s.isUnavailable {
		return entity.KeyRecord{}, false, entity.ErrKeysUnavailable
	}
	record, found := s.records[keyID]
	return record, found, nil
}

func (*authKeyStore) MarkUsed(string, time.Time) {}

// issue stores a new live key of a client with role, valid for an hour, and returns its text.
func (s *authKeyStore) issue(t *testing.T, role entity.Role) string {
	t.Helper()
	raw, key, err := entity.GenerateKey("live")
	require.NoError(t, err)
	s.records[key.KeyID] = entity.KeyRecord{
		KeyID:      key.KeyID,
		Env:        key.Env,
		ClientID:   uuid.New(),
		ClientName: "client-" + string(role),
		Role:       role,
		SecretHash: sha256.Sum256(key.Secret[:]),
		ExpiresAt:  time.Now().Add(time.Hour),
	}
	return raw
}

// authOptions are testOptions with the real API-key authenticator over store.
func authOptions(store *authKeyStore, routes func(r chi.Router)) webserver.Options {
	opts := testOptions(routes)
	opts.Authenticator = middleware.NewAPIKeyAuthenticator(store, time.Now)
	return opts
}

// authRequest builds a request that carries key in X-API-Key, or no key when key is empty.
func authRequest(method, path, key string) *http.Request {
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	return req
}

func TestAPIPathsAnswerOnlyAuthenticatedCallersWithOrWithoutRoutes(t *testing.T) {
	store := newAuthKeyStore()
	adminKey := store.issue(t, entity.RoleAdmin)
	withRoutes := func(r chi.Router) { r.Get("/ok", okRoute) }
	tests := []struct {
		name                   string
		routes                 func(r chi.Router)
		isAuthenticatorMissing bool
		key                    string
		method                 string
		path                   string
		wantStatus             int
		wantCode               string // the problem code; empty for a 200
	}{
		{name: "no routes: keyless api root", method: "GET", path: "/api/v1", wantStatus: 401, wantCode: "auth.unauthenticated"},
		{name: "no routes: keyless api root with a slash", method: "GET", path: "/api/v1/", wantStatus: 401, wantCode: "auth.unauthenticated"},
		{name: "no routes: keyless unknown path", method: "GET", path: "/api/v1/nope", wantStatus: 401, wantCode: "auth.unauthenticated"},
		{name: "no routes: keyless other method", method: "POST", path: "/api/v1/ok", wantStatus: 401, wantCode: "auth.unauthenticated"},
		{name: "no routes: valid key on an unknown path", key: adminKey, method: "GET", path: "/api/v1/nope", wantStatus: 404,
			wantCode: "route.not_found"},
		{name: "routes: keyless api root", routes: withRoutes, method: "GET", path: "/api/v1", wantStatus: 401,
			wantCode: "auth.unauthenticated"},
		{name: "routes: keyless api root with a slash", routes: withRoutes, method: "GET", path: "/api/v1/", wantStatus: 401,
			wantCode: "auth.unauthenticated"},
		{name: "routes: keyless unknown path", routes: withRoutes, method: "GET", path: "/api/v1/nope", wantStatus: 401,
			wantCode: "auth.unauthenticated"},
		{name: "routes: keyless wrong method", routes: withRoutes, method: "POST", path: "/api/v1/ok", wantStatus: 401,
			wantCode: "auth.unauthenticated"},
		{name: "routes: valid key on an unknown path", routes: withRoutes, key: adminKey, method: "GET", path: "/api/v1/nope",
			wantStatus: 404, wantCode: "route.not_found"},
		{name: "routes: valid key with a wrong method", routes: withRoutes, key: adminKey, method: "POST", path: "/api/v1/ok",
			wantStatus: 405, wantCode: "route.method_not_allowed"},
		{name: "routes: valid key on a route", routes: withRoutes, key: adminKey, method: "GET", path: "/api/v1/ok", wantStatus: 200},
		{name: "keyless livez", method: "GET", path: "/livez", wantStatus: 200},
		{name: "keyless readyz", method: "GET", path: "/readyz", wantStatus: 200},
		{name: "keyless unknown path outside the api", method: "GET", path: "/nope", wantStatus: 404, wantCode: "route.not_found"},
		{name: "no authenticator: valid key on a route", routes: withRoutes, isAuthenticatorMissing: true, key: adminKey,
			method: "GET", path: "/api/v1/ok", wantStatus: 401, wantCode: "auth.unauthenticated"},
		{name: "no authenticator: valid key on an unknown path", isAuthenticatorMissing: true, key: adminKey,
			method: "GET", path: "/api/v1/nope", wantStatus: 401, wantCode: "auth.unauthenticated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := authOptions(store, tt.routes)
			if tt.isAuthenticatorMissing {
				opts.Authenticator = nil
			}
			srv := webserver.New(opts)

			rec, _ := serveRequest(srv, zapcore.InfoLevel, authRequest(tt.method, tt.path, tt.key))

			require.Equal(t, tt.wantStatus, rec.Code, "%s %s: %s", tt.method, tt.path, rec.Body)
			if tt.wantCode != "" {
				assert.Equal(t, tt.wantCode, decodeProblem(t, rec)["code"])
			}
		})
	}
}

func TestAKeylessRequestToASaturatedServerIsShedBeforeItIsAuthenticated(t *testing.T) {
	store := newAuthKeyStore()
	adminKey := store.issue(t, entity.RoleAdmin)
	block := newBlocker(t)
	opts := authOptions(store, func(r chi.Router) {
		r.Get("/block", block.route)
		r.Get("/ok", okRoute)
	})
	opts.MaxInFlight = 1
	srv := webserver.New(opts)
	go srv.Handler().ServeHTTP(httptest.NewRecorder(), authRequest(http.MethodGet, "/api/v1/block", adminKey))
	waitFor(t, block.started, "the authenticated request that fills the load shed")

	rec, _ := serveRequest(srv, zapcore.InfoLevel, authRequest(http.MethodGet, "/api/v1/ok", ""))

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "server.overloaded", decodeProblem(t, rec)["code"])
}

func TestAuthRejectionsAreCountedByReasonAlsoWhenTheAPIHasNoRoutes(t *testing.T) {
	provider, reader := webservertest.NewMeterProvider()
	store := newAuthKeyStore()
	viewerKey := store.issue(t, entity.RoleViewer)
	noRoutes := authOptions(store, nil)
	noRoutes.MeterProvider = provider
	guarded := authOptions(store, func(r chi.Router) {
		r.With(middleware.Require(entity.PermVesselsWrite)).Post("/vessels", okRoute)
	})
	guarded.MeterProvider = provider
	noRoutesSrv, guardedSrv := webserver.New(noRoutes), webserver.New(guarded)

	unauthenticated, _ := serveRequest(noRoutesSrv, zapcore.InfoLevel, authRequest(http.MethodGet, "/api/v1/nope", ""))
	forbidden, _ := serveRequest(guardedSrv, zapcore.InfoLevel, authRequest(http.MethodPost, "/api/v1/vessels", viewerKey))
	store.isUnavailable = true
	unavailable, _ := serveRequest(noRoutesSrv, zapcore.InfoLevel, authRequest(http.MethodGet, "/api/v1/nope", viewerKey))

	require.Equal(t, []int{401, 403, 503}, []int{unauthenticated.Code, forbidden.Code, unavailable.Code})
	assert.Equal(t, map[string]int64{
		"server.overloaded":    0,
		"request.timeout":      0,
		"auth.unauthenticated": 1,
		"auth.forbidden":       1,
		"auth.unavailable":     1,
	}, webservertest.RejectedCounts(t, reader))
}

func TestNoSpanAttributeOrLogLineHoldsTheSecretOfAKeyWhoseRequestPanics(t *testing.T) {
	store := newAuthKeyStore()
	adminKey := store.issue(t, entity.RoleAdmin)
	secret := adminKey[strings.LastIndex(adminKey, "_")+1:]
	opts, recorder, _ := withTelemetry(authOptions(store, func(r chi.Router) { r.Get("/boom", panicRoute) }))
	srv := webserver.New(opts)

	rec, logs := serveRequest(srv, zapcore.DebugLevel, authRequest(http.MethodGet, "/api/v1/boom", adminKey))

	require.Equal(t, http.StatusInternalServerError, rec.Code, "the request must pass authentication and reach the panic")
	require.Len(t, logs.FilterMessage("panic recovered").All(), 1)
	span := onlySpan(t, recorder)
	var recorded []string
	for _, kv := range span.Attributes() {
		recorded = append(recorded, "span attribute "+string(kv.Key)+"="+kv.Value.String())
	}
	for _, event := range span.Events() {
		for _, kv := range event.Attributes {
			recorded = append(recorded, "span event "+event.Name+" "+string(kv.Key)+"="+kv.Value.String())
		}
	}
	for _, line := range logs.All() {
		recorded = append(recorded, fmt.Sprintf("log line %q %v", line.Message, line.ContextMap()))
	}
	recorded = append(recorded, "span status "+span.Status().Description, "body "+rec.Body.String())
	for _, text := range recorded {
		assert.NotContains(t, text, secret)
	}
}
