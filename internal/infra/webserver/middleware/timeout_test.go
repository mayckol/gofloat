package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
	"github.com/mayckol/gofloat/pkg/apperr"
)

const timeoutWindow = 10 * time.Second

func timeoutGet(ctx context.Context, h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
	return rec
}

func timeoutCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body is not JSON: %s", rec.Body)
	return body.Code
}

// timeoutSucceedAfter works for d, then answers "done" unless its context has expired meanwhile,
// in which case it returns the context error, as a handler that honours its context does.
func timeoutSucceedAfter(d time.Duration) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		time.Sleep(d)
		if err := r.Context().Err(); err != nil {
			return err
		}
		_, err := w.Write([]byte("done"))
		return err
	}
}

func waitForContext(_ http.ResponseWriter, r *http.Request) error {
	<-r.Context().Done()
	return r.Context().Err()
}

// Only the 503 request.timeout answer of Handle is a timeout rejection.
func TestTimeoutAnswersThroughHandleOnlyWhenTheDeadlinePassed(t *testing.T) {
	writeThenWaitPastTheDeadline := func(w http.ResponseWriter, r *http.Request) error {
		_, _ = w.Write([]byte("done"))
		return waitForContext(w, r)
	}
	unavailable := func(http.ResponseWriter, *http.Request) error {
		return apperr.ErrUnavailable
	}
	tests := []struct {
		name         string
		fn           func(http.ResponseWriter, *http.Request) error
		wantStatus   int
		wantCode     string
		wantTimeouts int64
	}{
		{"finishes 1ms before the deadline", timeoutSucceedAfter(timeoutWindow - time.Millisecond), http.StatusOK, "", 0},
		{"waits on its context past the deadline", waitForContext, http.StatusServiceUnavailable, "request.timeout", 1},
		{"wrote 200 and then gets the deadline error", writeThenWaitPastTheDeadline, http.StatusOK, "", 0},
		{"returns an unavailable error", unavailable, http.StatusServiceUnavailable, "server.unavailable", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, reader := webservertest.WithRejectedCounter()
				h := middleware.Timeout(timeoutWindow)(handlers.Handle(tt.fn))

				rec := timeoutGet(ctx, h, "/api/v1/vessels")

				assert.Equal(t, tt.wantStatus, rec.Code)
				assert.Equal(t, map[string]int64{"server.overloaded": 0, "request.timeout": tt.wantTimeouts}, webservertest.RejectedCounts(t, reader))
				if tt.wantCode == "" {
					assert.Equal(t, "done", rec.Body.String())
					return
				}
				assert.Equal(t, tt.wantCode, timeoutCode(t, rec))
				assert.Equal(t, "1", rec.Header().Get("Retry-After"))
			})
		})
	}
}

func TestTimeoutGivesEachRequestAFreshWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, reader := webservertest.WithRejectedCounter()
		h := middleware.Timeout(timeoutWindow)(handlers.Handle(func(w http.ResponseWriter, r *http.Request) error {
			if r.URL.Path == "/slow" {
				return waitForContext(w, r)
			}
			return timeoutSucceedAfter(timeoutWindow-time.Millisecond)(w, r)
		}))

		slow := timeoutGet(ctx, h, "/slow")
		require.Equal(t, http.StatusServiceUnavailable, slow.Code)

		next := timeoutGet(ctx, h, "/fast")

		assert.Equal(t, http.StatusOK, next.Code)
		assert.Equal(t, map[string]int64{"server.overloaded": 0, "request.timeout": 1}, webservertest.RejectedCounts(t, reader),
			"only the slow request is counted")
	})
}
