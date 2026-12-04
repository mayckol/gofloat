//go:build integration

// Package testbin builds and runs the project's binaries for integration tests.
package testbin

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// RunBinary builds the main package pkg (a full import path) and runs it in workDir
// with exactly the variables in env.
func RunBinary(t *testing.T, pkg, workDir string, env []string) (stdout, stderr string, exitCode int) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), filepath.Base(pkg))
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, pkg).CombinedOutput()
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

// OneJSONLine decodes out, which must hold exactly one line holding one JSON object.
func OneJSONLine(t *testing.T, out string) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 1, "want exactly one line, got: %q", out)
	var line map[string]any
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &line), "line is not a JSON object: %s", lines[0])
	return line
}
