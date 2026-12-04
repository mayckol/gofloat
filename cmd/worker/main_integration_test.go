//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runBinary builds the worker binary and runs it in workDir with exactly the variables in env.
func runBinary(t *testing.T, workDir string, env []string) (stdout, stderr string, exitCode int) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "worker")
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput()
	require.NoError(t, err, string(out))

	cmd := exec.CommandContext(t.Context(), bin)
	cmd.Dir = workDir
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return outBuf.String(), errBuf.String(), exitErr.ExitCode()
	}
	require.NoError(t, err)
	return outBuf.String(), errBuf.String(), 0
}

// oneJSONLine decodes out, which must hold exactly one line holding one JSON object.
func oneJSONLine(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 1, "want exactly one line, got: %q", out)
	var line map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &line), "line is not a JSON object: %s", lines[0])
	return line
}

func TestInvalidLogLevelExitsWithOneJSONErrorLineOnStderr(t *testing.T) {
	stdout, stderr, exitCode := runBinary(t, t.TempDir(), []string{"LOG_LEVEL=loud"})

	assert.Equal(t, 1, exitCode)
	assert.Empty(t, stdout, "no starting line may be written before the config is valid")
	line := oneJSONLine(t, stderr)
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

	stdout, stderr, exitCode := runBinary(t, workDir, []string{})

	assert.Equal(t, 0, exitCode)
	assert.Empty(t, stderr)
	line := oneJSONLine(t, stdout)
	assert.Equal(t, "info", line["level"])
	assert.Equal(t, "starting", line["msg"])
	assert.Equal(t, "worker", line["service"])
}
