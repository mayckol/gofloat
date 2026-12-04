package middleware_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

const timeoutWindow = 10 * time.Second

func timeoutGet(h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))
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
	failAfterDeadline := func(_ http.ResponseWriter, _ *http.Request) error {
		time.Sleep(timeoutWindow + time.Millisecond)
		return fmt.Errorf("load vessel: %w", errors.New("connection reset"))
	}
	tests := []struct {
		name       string
		fn         func(http.ResponseWriter, *http.Request) error
		wantStatus int
		wantCode   string
	}{
		{"finishes 1ms before the deadline", timeoutSucceedAfter(timeoutWindow - time.Millisecond), http.StatusOK, ""},
		{"waits on its context past the deadline", waitForContext, http.StatusServiceUnavailable, "request.timeout"},
		{"returns an unrelated error after the deadline", failAfterDeadline, http.StatusServiceUnavailable, "request.timeout"},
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
		h.ServeHTTP(slow, httptest.NewRequest(http.MethodGet, "/slow", nil))
		require.Equal(t, http.StatusServiceUnavailable, slow.Code)

		next := httptest.NewRecorder()
		h.ServeHTTP(next, httptest.NewRequest(http.MethodGet, "/fast", nil))

		assert.Equal(t, http.StatusOK, next.Code)
	})
}

// readDeadlineWriter is a ResponseWriter with a connection behind it: it records the read deadline set on it.
type readDeadlineWriter struct {
	*httptest.ResponseRecorder
	err      error
	deadline time.Time
}

func (w *readDeadlineWriter) SetReadDeadline(t time.Time) error {
	w.deadline = t
	return w.err
}

func TestTimeoutSetsTheConnectionReadDeadlineToTheContextDeadline(t *testing.T) {
	tests := []struct {
		name         string
		setErr       error
		wantWarnings int
	}{
		{"a connection that takes the deadline", nil, 0},
		{"a failure to set it is logged and the request goes on", errors.New("use of closed connection"), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			var contextDeadline time.Time
			var hasContextDeadline, handlerRan bool
			h := middleware.Timeout(timeoutWindow)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				handlerRan = true
				contextDeadline, hasContextDeadline = r.Context().Deadline()
			}))
			w := &readDeadlineWriter{ResponseRecorder: httptest.NewRecorder(), err: tt.setErr}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/vessels", strings.NewReader(`{"name":"ship"}`))
			req = req.WithContext(logger.WithContext(req.Context(), zap.New(core)))
			start := time.Now()

			h.ServeHTTP(w, req)

			require.True(t, handlerRan)
			require.True(t, hasContextDeadline)
			assert.True(t, contextDeadline.Equal(w.deadline), "read deadline %s differs from the context deadline %s", w.deadline, contextDeadline)
			assert.WithinDuration(t, start.Add(timeoutWindow), w.deadline, time.Second)
			assert.Equal(t, tt.wantWarnings, logs.FilterLevelExact(zap.WarnLevel).Len())
		})
	}
}

func TestTimeoutSetsNoReadDeadlineOnARequestWithoutABody(t *testing.T) {
	h := middleware.Timeout(timeoutWindow)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	w := &readDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}

	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))

	assert.True(t, w.deadline.IsZero(), "a bodiless request got read deadline %s", w.deadline)
}
