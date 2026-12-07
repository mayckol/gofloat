package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

func TestBothRecoversRaiseAnAbortHandlerPanicAgainAndWriteNothing(t *testing.T) {
	tests := []struct {
		name    string
		recover func(http.Handler) http.Handler
	}{
		{"outermost recover", middleware.Recover},
		{"recover inside the span", middleware.RecoverInSpan},
	}
	aborting := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/vessels", nil)

			assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
				tt.recover(aborting).ServeHTTP(rec, req)
			})
			assert.Empty(t, rec.Body.String(), "no problem body may be written for an aborted response")
			assert.Empty(t, rec.Header().Get("Content-Type"))
		})
	}
}

func TestRecoverWithoutARequestIDMiddlewareBeforeItMakesAUUIDv7ForTheHeaderBodyAndLog(t *testing.T) {
	panicking := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("before request id") })

	rec, logs := serveWithLogs(middleware.Recover(panicking), zapcore.DebugLevel, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/vessels", nil))

	id := rec.Header().Get("X-Request-ID")
	assertUUIDv7(t, id)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body is not one JSON object: %s", rec.Body)
	assert.Equal(t, id, body["request_id"])
	errorLines := logs.FilterLevelExact(zap.ErrorLevel).All()
	require.Len(t, errorLines, 1)
	assert.Equal(t, id, errorLines[0].ContextMap()["request_id"])
}
