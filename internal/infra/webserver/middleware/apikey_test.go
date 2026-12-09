package middleware_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

// fakeKeyStore holds its records in a map, counts the lookups and records MarkUsed.
type fakeKeyStore struct {
	records map[string]entity.KeyRecord
	err     error
	lookups int
	used    map[string]time.Time
}

func (s *fakeKeyStore) Lookup(keyID string) (entity.KeyRecord, bool, error) {
	s.lookups++
	if s.err != nil {
		return entity.KeyRecord{}, false, s.err
	}
	record, ok := s.records[keyID]
	return record, ok, nil
}

func (s *fakeKeyStore) MarkUsed(keyID string, at time.Time) {
	s.used[keyID] = at
}

// expiry is the expires_at of the stored key. It is in a zone other than UTC and has no fraction of
// a second, so an RFC 3339 header that holds it must turn it to UTC.
var expiry = time.Date(2027, 3, 1, 9, 30, 0, 0, time.FixedZone("BRT", -3*60*60))

// storedKey makes a live key and a store that holds it for client "acme" with role viewer, expiring at expiresAt.
func storedKey(t *testing.T, expiresAt time.Time) (string, entity.APIKey, *fakeKeyStore) {
	t.Helper()
	raw, key, err := entity.GenerateKey("live")
	require.NoError(t, err)
	store := &fakeKeyStore{
		records: map[string]entity.KeyRecord{key.KeyID: {
			KeyID:      key.KeyID,
			Env:        "live",
			ClientID:   uuid.MustParse("0193a1b2-0000-7000-8000-000000000001"),
			ClientName: "acme",
			Role:       entity.RoleViewer,
			SecretHash: sha256.Sum256(key.Secret[:]),
			ExpiresAt:  expiresAt,
		}},
		used: map[string]time.Time{},
	}
	return raw, key, store
}

// withBadChecksum changes the last character of a key, which is part of its checksum.
func withBadChecksum(raw string) string {
	last := "0"
	if strings.HasSuffix(raw, "0") {
		last = "1"
	}
	return raw[:len(raw)-1] + last
}

// apiKeyResult is what one request through Authenticate with the API-key authenticator gave.
type apiKeyResult struct {
	rec       *httptest.ResponseRecorder
	logs      *observer.ObservedLogs
	principal *entity.Principal
}

// serveAPIKey sends req through Authenticate(NewAPIKeyAuthenticator(store, clock)) to a handler that
// records the Principal it sees and answers status.
func serveAPIKey(store entity.KeyStore, now time.Time, req *http.Request, status int) apiKeyResult {
	core, logs := observer.New(zapcore.DebugLevel)
	req = req.WithContext(logger.WithContext(req.Context(), zap.New(core)))
	result := apiKeyResult{rec: httptest.NewRecorder(), logs: logs}
	authenticator := middleware.NewAPIKeyAuthenticator(store, func() time.Time { return now })
	middleware.Authenticate(authenticator)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := entity.PrincipalFrom(r.Context())
		result.principal = &principal
		w.WriteHeader(status)
	})).ServeHTTP(result.rec, req)
	return result
}

func keyRequest(keys ...string) *http.Request {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/vessels", nil)
	for _, key := range keys {
		req.Header.Add("X-API-Key", key)
	}
	return req
}

// assertNoSecret checks that neither the body nor any log line holds the secret part of raw.
func assertNoSecret(t *testing.T, raw string, result apiKeyResult) {
	t.Helper()
	secret := raw[strings.LastIndex(raw, "_")+1:]
	assert.NotContains(t, result.rec.Body.String(), secret, "body")
	for _, entry := range result.logs.All() {
		line := fmt.Sprint(entry.Message, entry.ContextMap())
		assert.NotContains(t, line, secret, "log line %q", entry.Message)
	}
}

// TC-17: every missing or invalid key gets the same 401, and only the info line says why.
func TestAPIKeyRefusesEveryMissingOrInvalidKeyWithTheSameGeneric401(t *testing.T) {
	now := expiry.Add(-30 * 24 * time.Hour)
	raw, key, store := storedKey(t, expiry)
	_, unknown, err := entity.GenerateKey("live")
	require.NoError(t, err)
	otherSecret := key
	otherSecret.Secret[0] ^= 0xff
	otherEnv := key
	otherEnv.Env = "test"

	queryOnly := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/vessels?X-API-Key="+raw+"&api_key="+raw, nil)
	tests := []struct {
		name        string
		req         *http.Request
		wantLookups int
		wantReason  string
		wantKeyID   string
	}{
		{name: "missing", req: keyRequest(), wantReason: "no API key"},
		{name: "empty", req: keyRequest(""), wantReason: "no API key"},
		{name: "duplicate header", req: keyRequest(raw, raw), wantReason: "more than one X-API-Key header"},
		{name: "query string only", req: queryOnly, wantReason: "no API key"},
		{name: "malformed", req: keyRequest("gf_live_" + key.KeyID + "_short"), wantReason: entity.ErrMalformedKey.Error()},
		{name: "bad checksum", req: keyRequest(withBadChecksum(raw)), wantReason: entity.ErrBadChecksum.Error()},
		{name: "unknown id", req: keyRequest(unknown.Encode()), wantLookups: 1, wantReason: "unknown key_id", wantKeyID: unknown.KeyID},
		{name: "wrong secret", req: keyRequest(otherSecret.Encode()), wantLookups: 1, wantReason: "wrong secret", wantKeyID: key.KeyID},
		{name: "env mismatch", req: keyRequest(otherEnv.Encode()), wantLookups: 1, wantReason: "env does not match the key", wantKeyID: key.KeyID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store.lookups = 0

			result := serveAPIKey(store, now, tt.req, http.StatusOK)

			assert.Equal(t, http.StatusUnauthorized, result.rec.Code)
			assert.JSONEq(t, `{"type":"about:blank","title":"Unauthorized","status":401,"detail":"Authentication is required.",`+
				`"code":"auth.unauthenticated","request_id":""}`, result.rec.Body.String(), "no reason reaches the body")
			assert.Equal(t, `ApiKey realm="gofloat"`, result.rec.Header().Get("WWW-Authenticate"))
			assert.Nil(t, result.principal, "a refused request never reaches the handler")
			assert.Equal(t, tt.wantLookups, store.lookups, "lookups")
			assert.Empty(t, store.used, "a refused key is never marked used")

			lines := result.logs.All()
			require.Len(t, lines, 1, "one line per refusal")
			assert.Equal(t, zap.InfoLevel, lines[0].Level, "a refusal is the client's mistake")
			wantFields := map[string]any{"reason": tt.wantReason}
			if tt.wantKeyID != "" {
				wantFields["key_id"] = tt.wantKeyID
			}
			assert.Equal(t, wantFields, lines[0].ContextMap())
			assertNoSecret(t, raw, result)
		})
	}
}

// TC-18: a key works until the instant it expires and stays expired on retry, with no reload.
func TestAPIKeyExpiresExactlyAtExpiresAt(t *testing.T) {
	raw, _, store := storedKey(t, expiry)
	now := expiry.Add(-time.Nanosecond)
	authenticator := middleware.NewAPIKeyAuthenticator(store, func() time.Time { return now })
	handler := middleware.Authenticate(authenticator)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	tests := []struct {
		name       string
		now        time.Time
		wantStatus int
	}{
		{"1 ns before", expiry.Add(-time.Nanosecond), http.StatusOK},
		{"at expires_at", expiry, http.StatusUnauthorized},
		{"1 ns after", expiry.Add(time.Nanosecond), http.StatusUnauthorized},
		{"retry after expiry", expiry.Add(time.Nanosecond), http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now = tt.now
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, keyRequest(raw))

			require.Equal(t, tt.wantStatus, response.Code)
			if tt.wantStatus == http.StatusUnauthorized {
				assert.JSONEq(t, `{"type":"about:blank","title":"Unauthorized","status":401,"detail":"Authentication is required.",`+
					`"code":"auth.unauthenticated","request_id":""}`, response.Body.String())
			}
		})
	}
}

// TC-20: within 14 days of expiry every authenticated response warns, whatever its status; a 401 never does.
func TestAPIKeyWarnsOfExpiryWithin14Days(t *testing.T) {
	raw, key, store := storedKey(t, expiry)
	wrongSecret := key
	wrongSecret.Secret[0] ^= 0xff
	fourteenDays := 14 * 24 * time.Hour
	tests := []struct {
		name          string
		now           time.Time
		key           string
		handlerStatus int
		wantStatus    int
		wantHeader    string
	}{
		{"exactly 14 days left", expiry.Add(-fourteenDays), raw, http.StatusOK, http.StatusOK, "2027-03-01T12:30:00Z"},
		{"14 days and 1 s left", expiry.Add(-fourteenDays - time.Second), raw, http.StatusOK, http.StatusOK, ""},
		{"a 403 of that key", expiry.Add(-time.Hour), raw, http.StatusForbidden, http.StatusForbidden, "2027-03-01T12:30:00Z"},
		{"a 404 of that key", expiry.Add(-time.Hour), raw, http.StatusNotFound, http.StatusNotFound, "2027-03-01T12:30:00Z"},
		{"a 401 within the window", expiry.Add(-time.Hour), wrongSecret.Encode(), http.StatusOK, http.StatusUnauthorized, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := serveAPIKey(store, tt.now, keyRequest(tt.key), tt.handlerStatus)

			assert.Equal(t, tt.wantStatus, result.rec.Code)
			assert.Equal(t, tt.wantHeader, result.rec.Header().Get("X-API-Key-Expires-At"))
		})
	}
}

func TestAPIKeyAuthenticatesAsItsClientAndMarksTheKeyUsed(t *testing.T) {
	now := expiry.Add(-30 * 24 * time.Hour)
	raw, key, store := storedKey(t, expiry)

	result := serveAPIKey(store, now, keyRequest(raw), http.StatusOK)

	assert.Equal(t, http.StatusOK, result.rec.Code)
	require.NotNil(t, result.principal, "the handler ran")
	assert.Equal(t, entity.Principal{
		Kind:                entity.PrincipalClient,
		ID:                  uuid.MustParse("0193a1b2-0000-7000-8000-000000000001"),
		Name:                "acme",
		Role:                entity.RoleViewer,
		CredentialID:        key.KeyID,
		CredentialExpiresAt: expiry,
	}, *result.principal)
	assert.Equal(t, map[string]time.Time{key.KeyID: now}, store.used)
	assert.Zero(t, result.logs.Len(), "an accepted key writes no line of its own")
}

func TestAPIKeyAnswers503WithoutJudgingAWellFormedKeyWhileTheKeysAreUnavailable(t *testing.T) {
	raw, _, store := storedKey(t, expiry)
	store.err = entity.ErrKeysUnavailable
	tests := []struct {
		name       string
		key        string
		wantStatus int
	}{
		{"a well-formed key", raw, http.StatusServiceUnavailable},
		{"a bad checksum stays 401", withBadChecksum(raw), http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := serveAPIKey(store, expiry.Add(-time.Hour), keyRequest(tt.key), http.StatusOK)

			assert.Equal(t, tt.wantStatus, result.rec.Code)
			assert.Nil(t, result.principal)
		})
	}
}
