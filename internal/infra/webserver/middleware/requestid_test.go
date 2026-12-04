package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

func TestRequestIDReusesASafeIDAndReplacesAnyOtherWithAUUIDv7(t *testing.T) {
	longestSafeID := strings.Repeat("aZ09._-", 9) + "a" // 64 characters, every kind of safe one
	tests := []struct {
		name    string
		sent    string // sent == "" means no header at all
		isReuse bool
	}{
		{name: "a short safe id", sent: "abc-123", isReuse: true},
		{name: "exactly 64 safe characters", sent: longestSafeID, isReuse: true},
		{name: "65 characters", sent: longestSafeID + "a"},
		{name: "a newline inside", sent: "abc\ndef"},
		{name: "a trailing newline", sent: "abc\n"},
		{name: "a space", sent: "abc def"},
		{name: "a less-than sign", sent: "<script>"},
		{name: "no header", sent: ""},
	}
	require.Len(t, longestSafeID, 64)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var idSeenByHandler string
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				idSeenByHandler = w.Header().Get("X-Request-ID")
				logger.FromContext(r.Context()).Info("from the handler")
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/vessels", nil)
			if tt.sent != "" {
				req.Header.Set("X-Request-ID", tt.sent)
			}

			rec, logs := serveWithLogs(middleware.RequestID(handler), zapcore.InfoLevel, req)

			id := rec.Header().Get("X-Request-ID")
			if tt.isReuse {
				assert.Equal(t, tt.sent, id)
			} else {
				assertUUIDv7(t, id)
			}
			assert.Equal(t, id, idSeenByHandler, "the header must be set before the handler runs")
			lines := logs.All()
			require.Len(t, lines, 1)
			assert.Equal(t, id, lines[0].ContextMap()["request_id"], "the handler's log line must carry the response's id")
		})
	}
}

func assertUUIDv7(t *testing.T, id string) {
	t.Helper()
	parsed, err := uuid.Parse(id)
	require.NoError(t, err, "request id %q is not a UUID", id)
	assert.Equal(t, uuid.Version(7), parsed.Version())
}
