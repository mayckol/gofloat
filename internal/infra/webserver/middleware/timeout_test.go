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
)

const timeoutWindow = 10 * time.Second

func timeoutGet(h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/vessels", nil))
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

func TestTimeoutAnswersThroughHandleOnlyWhenTheDeadlinePassed(t *testing.T) {
	waitForContext := func(_ http.ResponseWriter, r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	}
	tests := []struct {
		name       string
		fn         func(http.ResponseWriter, *http.Request) error
		wantStatus int
		wantCode   string
	}{
		{"finishes 1ms before the deadline", timeoutSucceedAfter(timeoutWindow - time.Millisecond), http.StatusOK, ""},
		{"waits on its context past the deadline", waitForContext, http.StatusServiceUnavailable, "request.timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := middleware.Timeout(timeoutWindow)(handlers.Handle(tt.fn))

				rec := timeoutGet(h)

				assert.Equal(t, tt.wantStatus, rec.Code)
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
		h := middleware.Timeout(timeoutWindow)(handlers.Handle(func(w http.ResponseWriter, r *http.Request) error {
			if r.URL.Path == "/slow" {
				<-r.Context().Done()
				return r.Context().Err()
			}
			return timeoutSucceedAfter(timeoutWindow-time.Millisecond)(w, r)
		}))

		slow := httptest.NewRecorder()
		h.ServeHTTP(slow, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/slow", nil))
		require.Equal(t, http.StatusServiceUnavailable, slow.Code)

		next := httptest.NewRecorder()
		h.ServeHTTP(next, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/fast", nil))

		assert.Equal(t, http.StatusOK, next.Code)
	})
}
