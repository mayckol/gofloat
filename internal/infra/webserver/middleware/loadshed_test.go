package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

func loadShedRequest(path string) *http.Request {
	return httptest.NewRequest(http.MethodGet, path, nil)
}

func TestLoadShedRejectsTheRequestBeyondTheLimitAtOnceAndServesAgainAfterARelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var reachedHandler atomic.Int32
		h := middleware.LoadShed(2)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			reachedHandler.Add(1)
			if r.URL.Path == "/slow" {
				<-release
			}
		}))
		for range 2 {
			go h.ServeHTTP(httptest.NewRecorder(), loadShedRequest("/slow"))
		}
		synctest.Wait()
		require.EqualValues(t, 2, reachedHandler.Load(), "both slots are taken")

		core, logs := observer.New(zapcore.DebugLevel)
		third := loadShedRequest("/fast")
		third = third.WithContext(logger.WithContext(third.Context(), zap.New(core)))
		rejected := httptest.NewRecorder()
		h.ServeHTTP(rejected, third)

		assert.Equal(t, http.StatusServiceUnavailable, rejected.Code)
		assert.Equal(t, "1", rejected.Header().Get("Retry-After"))
		var body struct {
			Code string `json:"code"`
		}
		require.NoError(t, json.Unmarshal(rejected.Body.Bytes(), &body))
		assert.Equal(t, "server.overloaded", body.Code)
		assert.EqualValues(t, 2, reachedHandler.Load(), "the rejected request never reaches the handler")
		assert.Zero(t, logs.Len(), "a rejection writes no log line")

		release <- struct{}{}
		synctest.Wait()
		served := httptest.NewRecorder()
		h.ServeHTTP(served, loadShedRequest("/fast"))

		assert.Equal(t, http.StatusOK, served.Code)
		assert.EqualValues(t, 3, reachedHandler.Load())

		close(release)
	})
}

func TestLoadShedFreesTheSlotWhenTheHandlerPanics(t *testing.T) {
	h := middleware.LoadShed(1)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/panic" {
			panic("boom")
		}
	}))

	assert.PanicsWithValue(t, "boom", func() {
		h.ServeHTTP(httptest.NewRecorder(), loadShedRequest("/panic"))
	})
	next := httptest.NewRecorder()
	h.ServeHTTP(next, loadShedRequest("/ok"))

	assert.Equal(t, http.StatusOK, next.Code)
}
