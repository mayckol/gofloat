package middleware_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// fakeAuthenticator answers every request with the same Principal or error.
type fakeAuthenticator struct {
	principal entity.Principal
	err       error
}

func (a fakeAuthenticator) Authenticate(http.ResponseWriter, *http.Request) (entity.Principal, error) {
	return a.principal, a.err
}

var operator = entity.Principal{
	Kind:         entity.PrincipalClient,
	ID:           uuid.MustParse("0193a1b2-0000-7000-8000-000000000002"),
	Name:         "port-ops",
	Role:         entity.RoleOperator,
	CredentialID: "AbCdEf123456",
}

func TestAuthenticateRefusesUnlessTheAuthenticatorReturnsAPrincipal(t *testing.T) {
	tests := []struct {
		name          string
		authenticator middleware.Authenticator
		wantStatus    int
		wantCode      string
	}{
		{name: "no authenticator never fails open", authenticator: nil, wantStatus: 401, wantCode: "auth.unauthenticated"},
		{name: "an invalid credential", authenticator: fakeAuthenticator{err: apperr.ErrUnauthenticated}, wantStatus: 401,
			wantCode: "auth.unauthenticated"},
		{name: "keys unavailable", authenticator: fakeAuthenticator{err: entity.ErrKeysUnavailable}, wantStatus: 503,
			wantCode: "auth.unavailable"},
		{name: "an unplanned error still refuses", authenticator: fakeAuthenticator{err: errors.New("boom")}, wantStatus: 401,
			wantCode: "auth.unauthenticated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, reader := webservertest.WithRejectedCounter()
			reachedHandler := false
			h := middleware.Authenticate(tt.authenticator)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				reachedHandler = true
			}))
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/vessels", nil)
			req.Header.Set("X-API-Key", "gf_live_AbCdEf123456_x")

			h.ServeHTTP(rec, req)

			assert.Equal(t, tt.wantStatus, rec.Code)
			var body struct {
				Code string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tt.wantCode, body.Code)
			assert.False(t, reachedHandler, "a refused request never reaches the handler")
			assert.Equal(t, map[string]int64{"server.overloaded": 0, "request.timeout": 0, tt.wantCode: 1},
				webservertest.RejectedCounts(t, reader), "the refusal is counted under its code")
		})
	}
}

func TestAuthenticatePassesThePrincipalOnAndNamesTheCallerInTheAccessLog(t *testing.T) {
	ctx, reader := webservertest.WithRejectedCounter()
	ctx, identity := logger.WithIdentity(ctx)
	var seen entity.Principal
	var hasPrincipal bool
	h := middleware.Authenticate(fakeAuthenticator{principal: operator})(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen, hasPrincipal = entity.PrincipalFrom(r.Context())
	}))
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/vessels", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	require.True(t, hasPrincipal, "the handler sees a Principal")
	assert.Equal(t, operator, seen)
	assert.Equal(t, []zap.Field{logger.Client("port-ops"), logger.Role("operator"), logger.KeyID("AbCdEf123456")}, identity.Fields())
	assert.Equal(t, map[string]int64{"server.overloaded": 0, "request.timeout": 0}, webservertest.RejectedCounts(t, reader),
		"an authenticated request is not counted")
}
