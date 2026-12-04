package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// parseLines decodes every JSON line the logger wrote.
func parseLines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &line), "line is not one JSON object: %s", raw)
		lines = append(lines, line)
	}
	return lines
}

// bufferedLogger builds a logger at level and returns it with the buffer it writes to.
func bufferedLogger(t *testing.T, level string) (*bytes.Buffer, *zap.Logger) {
	t.Helper()
	var out bytes.Buffer
	l, err := build(level, &out)
	require.NoError(t, err)
	return &out, l
}

// useBase makes l the base logger until the test ends.
func useBase(t *testing.T, l *zap.Logger) {
	t.Helper()
	previous := base
	base = l
	t.Cleanup(func() { base = previous })
}

func TestBuildWritesOnlyLinesAtOrAboveTheLevel(t *testing.T) {
	tests := []struct {
		level string
		want  []string
	}{
		{"debug", []string{"debug", "info", "warn", "error"}},
		{"info", []string{"info", "warn", "error"}},
		{"warn", []string{"warn", "error"}},
		{"error", []string{"error"}},
	}
	for _, tt := range tests {
		t.Run(tt.level, func(t *testing.T) {
			out, l := bufferedLogger(t, tt.level)

			l.Debug("line")
			l.Info("line")
			l.Warn("line")
			l.Error("line")

			var written []string
			for _, line := range parseLines(t, out) {
				written = append(written, line["level"].(string))
			}
			assert.Equal(t, tt.want, written)
		})
	}
}

func TestBuildWritesOneJSONObjectWithLowercaseLevelAndUTCTimestamp(t *testing.T) {
	// A zone other than UTC, so a timestamp in local time cannot end in Z by luck.
	local := time.Local
	time.Local = time.FixedZone("UTC+2", 2*60*60)
	t.Cleanup(func() { time.Local = local })
	out, l := bufferedLogger(t, "info")

	l.Info("started", zap.String("service", "api"))

	lines := parseLines(t, out)
	require.Len(t, lines, 1)
	assert.Equal(t, "info", lines[0]["level"])
	assert.Equal(t, "started", lines[0]["msg"])
	assert.Equal(t, "api", lines[0]["service"])
	ts, ok := lines[0]["ts"].(string)
	require.True(t, ok, "ts must be a string, got %v", lines[0]["ts"])
	assert.True(t, strings.HasSuffix(ts, "Z"), "ts %q is not in UTC", ts)
	written, err := time.Parse(time.RFC3339Nano, ts)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), written, time.Minute)
}

func TestNewRejectsAnUnknownLevelAndKeepsTheBaseLogger(t *testing.T) {
	_, kept := bufferedLogger(t, "info")
	useBase(t, kept)

	l, err := New("loud")

	require.Error(t, err)
	assert.Nil(t, l)
	assert.Same(t, kept, FromContext(context.Background()))
}

func TestNewMakesTheLoggerItBuildsTheBaseLogger(t *testing.T) {
	_, earlier := bufferedLogger(t, "info")
	useBase(t, earlier)

	l, err := New("warn")

	require.NoError(t, err)
	assert.Same(t, l, FromContext(context.Background()))
}
