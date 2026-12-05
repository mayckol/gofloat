//go:build integration

// Package testbin builds and runs the project's binaries for integration tests.
package testbin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Bound is the longest any wait on a started binary may take, so a broken run fails instead of hanging.
const Bound = 10 * time.Second

// RunBinary builds the main package pkg (a full import path) and runs it in workDir
// with exactly the variables in env.
func RunBinary(t *testing.T, pkg, workDir string, env []string) (stdout, stderr string, exitCode int) {
	t.Helper()
	bin := build(t, pkg)

	ctx, cancel := context.WithTimeout(t.Context(), Bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = workDir
	cmd.Env = env
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	require.NoError(t, ctx.Err(), "the binary did not exit within %s; stdout: %s\nstderr: %s", Bound, &outBuf, &errBuf)

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return outBuf.String(), errBuf.String(), exitErr.ExitCode()
	}
	require.NoError(t, err)
	return outBuf.String(), errBuf.String(), 0
}

func build(t *testing.T, pkg string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), filepath.Base(pkg))
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, pkg).CombinedOutput()
	require.NoError(t, err, string(out))
	return bin
}

// Process is a binary started by StartBinary. It is killed when the test ends.
type Process struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdout *output
	stderr *output
	exited chan struct{}
}

// StartBinary builds the main package pkg (a full import path) and starts it in workDir with
// exactly the variables in env and the arguments args. It does not wait for the process.
func StartBinary(t *testing.T, pkg, workDir string, env []string, args ...string) *Process {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), build(t, pkg), args...)
	cmd.Dir = workDir
	cmd.Env = env
	p := &Process{t: t, cmd: cmd, stdout: newOutput(), stderr: newOutput(), exited: make(chan struct{})}
	cmd.Stdout = p.stdout
	cmd.Stderr = p.stderr
	require.NoError(t, cmd.Start())

	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-p.exited
	})
	return p
}

// WaitForLog waits until the process has written a JSON line on stdout whose msg is msg and
// returns that line. It fails the test when the process exits or within runs out first.
func (p *Process) WaitForLog(msg string, within time.Duration) map[string]any {
	p.t.Helper()
	timeout := time.After(within)
	for {
		text, changed := p.stdout.snapshot()
		if line, found := findLog(text, msg); found {
			return line
		}
		select {
		case <-changed:
		case <-p.exited:
			// The process may have written the line and then exited, with both events ready at once.
			if line, found := findLog(p.stdout.String(), msg); found {
				return line
			}
			require.FailNow(p.t, "the process exited before it logged "+strconv.Quote(msg), "stdout: %s\nstderr: %s", p.stdout, p.stderr)
		case <-timeout:
			require.FailNow(p.t, "the process did not log "+strconv.Quote(msg)+" within "+within.String(), "stdout: %s\nstderr: %s", p.stdout, p.stderr)
		}
	}
}

// Signal sends sig to the running process.
func (p *Process) Signal(sig os.Signal) {
	p.t.Helper()
	require.NoError(p.t, p.cmd.Process.Signal(sig), "the process is not running")
}

// Wait waits for the process to exit and returns what it wrote and its exit code.
// It fails the test when the process is still running after within.
func (p *Process) Wait(within time.Duration) (stdout, stderr string, exitCode int) {
	p.t.Helper()
	select {
	case <-p.exited:
	case <-time.After(within):
		require.FailNow(p.t, "the process did not exit within "+within.String(), "stdout: %s\nstderr: %s", p.stdout, p.stderr)
	}
	return p.stdout.String(), p.stderr.String(), p.cmd.ProcessState.ExitCode()
}

// RunningAfter waits for d and reports whether the process is still running then. It returns
// false as soon as the process exits.
func (p *Process) RunningAfter(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-p.exited:
		return false
	case <-timer.C:
	}
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// FreePort returns a loopback TCP port that nothing listens on.
func FreePort(t *testing.T) int {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	number, err := strconv.Atoi(port)
	require.NoError(t, err)
	return number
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

// findLog looks for a JSON line whose msg is msg. A line that is not complete yet does not parse and is skipped.
func findLog(out, msg string) (map[string]any, bool) {
	for text := range strings.SplitSeq(out, "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(text), &line) == nil && line["msg"] == msg {
			return line, true
		}
	}
	return nil, false
}

// output collects what a process writes and wakes the waiters at every write.
type output struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	changed chan struct{}
}

func newOutput() *output {
	return &output{changed: make(chan struct{})}
}

func (o *output) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.buf.Write(b)
	close(o.changed)
	o.changed = make(chan struct{})
	return len(b), nil
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// snapshot returns what was written so far and a channel that closes at the next write.
func (o *output) snapshot() (string, <-chan struct{}) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String(), o.changed
}
