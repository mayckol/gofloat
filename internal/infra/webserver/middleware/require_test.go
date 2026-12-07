package middleware_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
)

// readTracker is a request body that remembers whether anyone read it.
type readTracker struct {
	body   io.Reader
	isRead bool
}

func (b *readTracker) Read(p []byte) (int, error) {
	b.isRead = true
	return b.body.Read(p)
}

func TestRequireAnswersFromThePrincipalRoleBeforeTheBodyIsRead(t *testing.T) {
	viewer := &entity.Principal{Kind: entity.PrincipalClient, Name: "dashboard", Role: entity.RoleViewer, CredentialID: "k1"}
	fleetAdmin := &entity.Principal{Kind: entity.PrincipalClient, Name: "fleet", Role: entity.RoleFleetAdmin, CredentialID: "k2"}
	tests := []struct {
		name          string
		principal     *entity.Principal
		method        string
		permission    entity.Permission
		wantStatus    int
		wantCode      string
		wantWWWAuth   string
		wantForbidden int64
		wantUnauth    int64
	}{
		{name: "viewer writing a vessel is forbidden", principal: viewer, method: http.MethodPost,
			permission: entity.PermVesselsWrite, wantStatus: http.StatusForbidden, wantCode: "auth.forbidden", wantForbidden: 1},
		{name: "fleet_admin writing a vessel passes", principal: fleetAdmin, method: http.MethodPost,
			permission: entity.PermVesselsWrite, wantStatus: http.StatusOK},
		{name: "viewer reading vessels passes", principal: viewer, method: http.MethodGet,
			permission: entity.PermVesselsRead, wantStatus: http.StatusOK},
		{name: "no principal is unauthenticated", method: http.MethodGet,
			permission: entity.PermVesselsRead, wantStatus: http.StatusUnauthorized, wantCode: "auth.unauthenticated",
			wantWWWAuth: `ApiKey realm="gofloat"`, wantUnauth: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, reader := webservertest.WithRejectedCounter()
			if tt.principal != nil {
				ctx = entity.WithPrincipal(ctx, *tt.principal)
			}
			body := &readTracker{body: strings.NewReader(`{"name":"Ever Given"}`)}
			req := httptest.NewRequestWithContext(ctx, tt.method, "/api/v1/vessels", body)
			reachedHandler := false
			h := middleware.Require(tt.permission)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				reachedHandler = true
				_, _ = io.ReadAll(r.Body)
			}))

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			assert.Equal(t, tt.wantStatus, rec.Code)
			isServed := tt.wantStatus == http.StatusOK
			assert.Equal(t, isServed, reachedHandler, "the handler runs only when the request is served")
			assert.Equal(t, isServed, body.isRead, "the body is read only when the request is served")
			assert.Equal(t, tt.wantWWWAuth, rec.Header().Get("WWW-Authenticate"))
			counts := webservertest.RejectedCounts(t, reader)
			assert.Equal(t, tt.wantForbidden, counts["auth.forbidden"], "auth.forbidden rejections")
			assert.Equal(t, tt.wantUnauth, counts["auth.unauthenticated"], "auth.unauthenticated rejections")
			if isServed {
				return
			}
			var problem struct {
				Status int    `json:"status"`
				Code   string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &problem), "body %q", rec.Body.String())
			assert.Equal(t, tt.wantStatus, problem.Status)
			assert.Equal(t, tt.wantCode, problem.Code)
		})
	}
}
