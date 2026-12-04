package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

func TestAccessLogWritesEveryFieldAndTheIdentityALaterHandlerStored(t *testing.T) {
	authenticated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger.IdentityFromContext(r.Context()).Set("acme", "operator", "k1")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("12345"))
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/vessels?token=secret", nil)

	rec, logs := serveWithLogs(middleware.RequestID(middleware.AccessLog(authenticated)), zapcore.InfoLevel, req)

	lines := logs.All()
	require.Len(t, lines, 1)
	assert.Equal(t, "request", lines[0].Message)
	assert.Equal(t, zapcore.InfoLevel, lines[0].Level)
	assert.Equal(t, map[string]any{
		"method":      http.MethodPost,
		"path":        "/api/v1/vessels",
		"status":      int64(201),
		"bytes":       int64(5),
		"duration_ms": lines[0].ContextMap()["duration_ms"],
		"request_id":  rec.Header().Get("X-Request-ID"),
		"client":      "acme",
		"role":        "operator",
		"key_id":      "k1",
	}, lines[0].ContextMap())
	assert.IsType(t, float64(0), lines[0].ContextMap()["duration_ms"])
}

func TestAccessLogRecordsTheStatusAndBytesActuallyWrittenAndNoIdentityWhenNoneIsSet(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int64
		wantBytes  int64
	}{
		{
			name:       "nothing written is a 200",
			handler:    func(http.ResponseWriter, *http.Request) {},
			wantStatus: 200,
		},
		{
			name:       "a status without a body",
			handler:    func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
			wantStatus: 404,
		},
		{
			name:       "a body without a status is a 200",
			handler:    func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) },
			wantStatus: 200,
			wantBytes:  5,
		},
		{
			name: "the bytes of every write add up",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte("abc"))
				_, _ = w.Write([]byte("defg"))
			},
			wantStatus: 201,
			wantBytes:  7,
		},
		{
			name: "the first status wins, as net/http ignores a later one",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				w.WriteHeader(http.StatusInternalServerError)
			},
			wantStatus: 201,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, logs := serveWithLogs(middleware.AccessLog(tt.handler), zapcore.InfoLevel, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))

			lines := logs.All()
			require.Len(t, lines, 1)
			fields := lines[0].ContextMap()
			assert.Equal(t, tt.wantStatus, fields["status"])
			assert.Equal(t, tt.wantBytes, fields["bytes"])
			for _, key := range []string{"client", "role", "key_id"} {
				assert.NotContains(t, fields, key)
			}
		})
	}
}

func TestAccessLogWritesProbeLinesAtDebugLevelOnly(t *testing.T) {
	tests := []struct {
		path      string
		level     zapcore.Level
		wantLines []zapcore.Level
	}{
		{path: "/livez", level: zapcore.InfoLevel},
		{path: "/readyz", level: zapcore.InfoLevel},
		{path: "/livez", level: zapcore.DebugLevel, wantLines: []zapcore.Level{zapcore.DebugLevel}},
		{path: "/readyz", level: zapcore.DebugLevel, wantLines: []zapcore.Level{zapcore.DebugLevel}},
		{path: "/api/v1/vessels", level: zapcore.InfoLevel, wantLines: []zapcore.Level{zapcore.InfoLevel}},
	}
	for _, tt := range tests {
		t.Run(tt.path+" at "+tt.level.String(), func(t *testing.T) {
			_, logs := serveWithLogs(middleware.AccessLog(http.NotFoundHandler()), tt.level, httptest.NewRequest(http.MethodGet, tt.path, nil))

			var written []zapcore.Level
			for _, line := range logs.All() {
				written = append(written, line.Level)
			}
			assert.Equal(t, tt.wantLines, written)
		})
	}
}

func TestAccessLogDurationIsInMilliseconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		slow := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(250 * time.Millisecond) })

		_, logs := serveWithLogs(middleware.AccessLog(slow), zapcore.InfoLevel, httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil))

		lines := logs.All()
		require.Len(t, lines, 1)
		assert.InDelta(t, 250.0, lines[0].ContextMap()["duration_ms"], 0.001)
	})
}
