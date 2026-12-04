package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

// serveWithLogs serves req through next. The request logger records every line at level or above,
// as the base logger would write it when the server runs.
func serveWithLogs(next http.Handler, level zapcore.Level, req *http.Request) (*httptest.ResponseRecorder, *observer.ObservedLogs) {
	core, logs := observer.New(level)
	req = req.WithContext(logger.WithContext(req.Context(), zap.New(core)))
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, req)
	return rec, logs
}

// fullChain is the order the router composes: recover outside request id, outside the access log.
func fullChain(next http.Handler) http.Handler {
	return middleware.Recover(middleware.RequestID(middleware.AccessLog(next)))
}

// occurrences counts how many times a line carries key: a field added twice is written twice.
func occurrences(line observer.LoggedEntry, key string) int {
	count := 0
	for _, field := range line.Context {
		if field.Key == key {
			count++
		}
	}
	return count
}

func TestAPanicGivesA500ProblemOneErrorLineAndOneAccessLineAllWithTheResponsesRequestID(t *testing.T) {
	panicking := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("dsn=secret") })

	rec, logs := serveWithLogs(fullChain(panicking), zapcore.DebugLevel, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))

	id := rec.Header().Get("X-Request-ID")
	require.NotEmpty(t, id)
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body is not one JSON object: %s", rec.Body)
	assert.Equal(t, "internal", body["code"])
	assert.Equal(t, id, body["request_id"], "the body must carry the id of the response header")
	assert.NotContains(t, rec.Body.String(), "secret")
	assert.NotContains(t, rec.Body.String(), "goroutine", "the stack must stay out of the body")

	errorLines := logs.FilterLevelExact(zap.ErrorLevel).All()
	require.Len(t, errorLines, 1)
	assert.Equal(t, "dsn=secret", errorLines[0].ContextMap()["panic"])
	assert.Contains(t, errorLines[0].ContextMap()["stack"], "chain_test.go", "the stack must reach the panicking handler")
	assert.Equal(t, id, errorLines[0].ContextMap()["request_id"])
	assert.Equal(t, 1, occurrences(errorLines[0], "request_id"))

	accessLines := logs.FilterMessage("request").All()
	require.Len(t, accessLines, 1)
	assert.EqualValues(t, http.StatusInternalServerError, accessLines[0].ContextMap()["status"])
	assert.Equal(t, id, accessLines[0].ContextMap()["request_id"])
	assert.Equal(t, 1, occurrences(accessLines[0], "request_id"))
}

func TestAPanicAfterTheResponseStartedKeepsTheStatusAndBodyAndIsStillLogged(t *testing.T) {
	panicking := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		panic("late")
	})

	rec, logs := serveWithLogs(fullChain(panicking), zapcore.DebugLevel, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "partial", rec.Body.String(), "no problem body may follow what was already sent")
	errorLines := logs.FilterLevelExact(zap.ErrorLevel).All()
	require.Len(t, errorLines, 1)
	assert.Equal(t, "late", errorLines[0].ContextMap()["panic"])
	accessLines := logs.FilterMessage("request").All()
	require.Len(t, accessLines, 1)
	assert.EqualValues(t, http.StatusOK, accessLines[0].ContextMap()["status"])
	assert.EqualValues(t, len("partial"), accessLines[0].ContextMap()["bytes"])
}

// connection stands for the real connection: it accepts a read deadline, as net/http's writer does.
type connection struct {
	*httptest.ResponseRecorder
	readDeadline time.Time
}

func (c *connection) SetReadDeadline(deadline time.Time) error {
	c.readDeadline = deadline
	return nil
}

func TestTheWritersOfTheChainLetAHandlerSetTheReadDeadlineOfTheConnection(t *testing.T) {
	deadline := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var deadlineErr error
	setsDeadline := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		deadlineErr = http.NewResponseController(w).SetReadDeadline(deadline)
	})
	conn := &connection{ResponseRecorder: httptest.NewRecorder()}

	fullChain(setsDeadline).ServeHTTP(conn, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))

	require.NoError(t, deadlineErr)
	assert.Equal(t, deadline, conn.readDeadline)
}
