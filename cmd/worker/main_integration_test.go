//go:build integration

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/platform/testbin"
)

const workerPackage = "github.com/mayckol/gofloat/cmd/worker"

func TestInvalidLogLevelExitsWithOneJSONErrorLineOnStderr(t *testing.T) {
	stdout, stderr, exitCode := testbin.RunBinary(t, workerPackage, t.TempDir(), []string{"LOG_LEVEL=loud"})

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "no starting line may be written before the config is valid")
	line := testbin.OneJSONLine(t, stderr)
	assert.Equal(t, "error", line["level"])
	assert.Equal(t, "invalid config", line["msg"])
	assert.Equal(t, "LOG_LEVEL: must be one of debug info warn error", line["error"])
	ts, isString := line["ts"].(string)
	require.True(t, isString, "ts is not a string: %v", line["ts"])
	_, err := time.Parse(time.RFC3339Nano, ts)
	require.NoError(t, err, "ts is not RFC 3339")
	assert.True(t, strings.HasSuffix(ts, "Z"), "ts %s is not UTC", ts)
}

func TestStartsWithTheDefaultLevelAndIgnoresADotEnvFile(t *testing.T) {
	workDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("LOG_LEVEL=loud\n"), 0o600))

	stdout, stderr, exitCode := testbin.RunBinary(t, workerPackage, workDir, []string{})

	assert.Equal(t, 0, exitCode)
	assert.Empty(t, stderr)
	line := testbin.OneJSONLine(t, stdout)
	assert.Equal(t, "info", line["level"])
	assert.Equal(t, "starting", line["msg"])
	assert.Equal(t, "worker", line["service"])
}
