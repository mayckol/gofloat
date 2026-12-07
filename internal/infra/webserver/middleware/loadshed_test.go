package middleware_test

import (
	"context"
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
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
)

func loadShedRequest(ctx context.Context, path string) *http.Request {
	return httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
}

func TestLoadShedRejectsTheRequestBeyondTheLimitAtOnceAndServesAgainAfterARelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, reader := webservertest.WithRejectedCounter()
		release := make(chan struct{})
		var reachedHandler atomic.Int32
		h := middleware.LoadShed(2)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			reachedHandler.Add(1)
			if r.URL.Path == "/slow" {
				<-release
			}
		}))
		for range 2 {
			go h.ServeHTTP(httptest.NewRecorder(), loadShedRequest(ctx, "/slow"))
		}
		synctest.Wait()
		require.EqualValues(t, 2, reachedHandler.Load(), "both slots are taken")

		core, logs := observer.New(zapcore.DebugLevel)
		rejected := httptest.NewRecorder()
		h.ServeHTTP(rejected, loadShedRequest(logger.WithContext(ctx, zap.New(core)), "/fast"))

		assert.Equal(t, http.StatusServiceUnavailable, rejected.Code)
		assert.Equal(t, "1", rejected.Header().Get("Retry-After"))
		var body struct {
			Code string `json:"code"`
		}
		require.NoError(t, json.Unmarshal(rejected.Body.Bytes(), &body))
		assert.Equal(t, "server.overloaded", body.Code)
		assert.EqualValues(t, 2, reachedHandler.Load(), "the rejected request never reaches the handler")
		assert.Zero(t, logs.Len(), "a rejection writes no log line")
		assert.Equal(t, map[string]int64{"server.overloaded": 1, "request.timeout": 0}, webservertest.RejectedCounts(t, reader),
			"after the rejection")

		release <- struct{}{}
		synctest.Wait()
		served := httptest.NewRecorder()
		h.ServeHTTP(served, loadShedRequest(ctx, "/fast"))

		assert.Equal(t, http.StatusOK, served.Code)
		assert.EqualValues(t, 3, reachedHandler.Load())
		assert.Equal(t, map[string]int64{"server.overloaded": 1, "request.timeout": 0}, webservertest.RejectedCounts(t, reader),
			"a served request is not counted")

		close(release)
	})
}
