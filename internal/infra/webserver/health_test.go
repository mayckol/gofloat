package webserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver"
)

const probeRequestID = "req-1"

func passes(context.Context) error { return nil }

func failsWith(err error) webserver.ReadinessCheck {
	return func(context.Context) error { return err }
}

// readyz calls /readyz on a request that already has an X-Request-ID, as the request id middleware leaves it.
// It returns the response and the log lines written.
func readyz(t *testing.T, rd *webserver.Readiness) (*httptest.ResponseRecorder, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	ctx := logger.WithContext(context.Background(), zap.New(core))
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", probeRequestID)

	rd.Readyz(rec, req)

	return rec, logs
}

func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body is not one JSON object: %s", rec.Body)
	return body
}

func TestLivezAnswersOk(t *testing.T) {
	rec := httptest.NewRecorder()

	webserver.Livez(rec, httptest.NewRequest(http.MethodGet, "/livez", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestReadyzWithNoChecksIsReady(t *testing.T) {
	rec, logs := readyz(t, &webserver.Readiness{})

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"status":"ready"}`, rec.Body.String())
	assert.Zero(t, logs.Len())
}

func TestReadyzNamesOnlyTheFailingChecksAndNeverTheirError(t *testing.T) {
	rd := &webserver.Readiness{}
	rd.Register("postgres", failsWith(errors.New("dial 10.0.0.5:5432 refused")))
	rd.Register("cache", passes)
	rd.Register("kafka", failsWith(errors.New("no broker at 10.0.0.9:9092")))

	rec, logs := readyz(t, rd)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))
	body := decodeProblem(t, rec)
	assert.Equal(t, "server.not_ready", body["code"])
	assert.Equal(t, probeRequestID, body["request_id"])
	detail := body["detail"].(string)
	assert.Contains(t, detail, "postgres")
	assert.Contains(t, detail, "kafka")
	assert.NotContains(t, detail, "cache")
	assert.NotContains(t, rec.Body.String(), "10.0.0.")

	warnings := logs.FilterLevelExact(zap.WarnLevel).All()
	require.Len(t, warnings, 2, "one warn line per failing check")
	assert.Equal(t, "postgres", warnings[0].ContextMap()["check"])
	assert.Equal(t, "dial 10.0.0.5:5432 refused", warnings[0].ContextMap()["error"])
	assert.Equal(t, "kafka", warnings[1].ContextMap()["check"])
	assert.Equal(t, "no broker at 10.0.0.9:9092", warnings[1].ContextMap()["error"])
}

func TestReadyzRunsTheChecksOnEveryRequest(t *testing.T) {
	var isUp atomic.Bool
	rd := &webserver.Readiness{}
	rd.Register("postgres", func(context.Context) error {
		if isUp.Load() {
			return nil
		}
		return errors.New("down")
	})

	down, _ := readyz(t, rd)
	isUp.Store(true)
	up, _ := readyz(t, rd)
	isUp.Store(false)
	downAgain, _ := readyz(t, rd)

	assert.Equal(t, http.StatusServiceUnavailable, down.Code)
	assert.Equal(t, http.StatusOK, up.Code)
	assert.Equal(t, http.StatusServiceUnavailable, downAgain.Code)
}

func TestReadyzCountsAPanickingCheckAsFailed(t *testing.T) {
	rd := &webserver.Readiness{}
	rd.Register("postgres", func(context.Context) error { panic("dsn=secret") })

	rec, _ := readyz(t, rd)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "server.not_ready", decodeProblem(t, rec)["code"])
	assert.NotContains(t, rec.Body.String(), "secret")
}

func TestReadyzGivesEachCheckTwoSeconds(t *testing.T) {
	tests := []struct {
		name        string
		check       webserver.ReadinessCheck
		wantStatus  int
		wantElapsed time.Duration
	}{
		{
			name: "a check blocked on its context fails at 2 s",
			check: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
			wantStatus:  http.StatusServiceUnavailable,
			wantElapsed: 2 * time.Second,
		},
		{
			name: "a check that ignores its context fails at 2 s",
			check: func(context.Context) error {
				time.Sleep(time.Hour)
				return nil
			},
			wantStatus:  http.StatusServiceUnavailable,
			wantElapsed: 2 * time.Second,
		},
		{
			name: "a check that passes just before 2 s is ready",
			check: func(context.Context) error {
				time.Sleep(1999 * time.Millisecond)
				return nil
			},
			wantStatus:  http.StatusOK,
			wantElapsed: 1999 * time.Millisecond,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rd := &webserver.Readiness{}
				rd.Register("postgres", tt.check)

				start := time.Now()
				rec, _ := readyz(t, rd)

				assert.Equal(t, tt.wantStatus, rec.Code)
				assert.Equal(t, tt.wantElapsed, time.Since(start))

				// The bubble waits for a check that ignored its context; let the fake clock run it out.
				time.Sleep(time.Hour)
			})
		})
	}
}

func TestReadyzAfterMarkNotReadyAnswersShuttingDownWhateverTheChecksSay(t *testing.T) {
	tests := []struct {
		name  string
		check webserver.ReadinessCheck
	}{
		{name: "all checks pass", check: passes},
		{name: "a check fails", check: failsWith(errors.New("down"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rd := &webserver.Readiness{}
			rd.Register("postgres", tt.check)
			rd.MarkNotReady()

			rec, _ := readyz(t, rd)

			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Equal(t, "1", rec.Header().Get("Retry-After"))
			body := decodeProblem(t, rec)
			assert.Equal(t, "server.shutting_down", body["code"])
			assert.Equal(t, probeRequestID, body["request_id"])
		})
	}
}
