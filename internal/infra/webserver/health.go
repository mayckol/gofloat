package webserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// ReadinessCheck reports whether one dependency can serve: nil when it can.
// It should stop when ctx ends; /readyz gives every check 2 s.
type ReadinessCheck func(ctx context.Context) error

type namedCheck struct {
	name  string
	check ReadinessCheck
}

// failedCheck is a check that returned an error or ran out of time.
type failedCheck struct {
	name string
	err  error
}

// Readiness is the registry of named checks behind /readyz.
// The zero value is an empty registry, ready to use.
type Readiness struct {
	mu             sync.RWMutex
	checks         []namedCheck
	isShuttingDown atomic.Bool
}

// Register adds a named check. The name is sent to clients, so it must not hold anything private.
func (rd *Readiness) Register(name string, check ReadinessCheck) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	rd.checks = append(rd.checks, namedCheck{name: name, check: check})
}

// MarkNotReady makes /readyz answer 503 server.shutting_down from now on, whatever the checks say.
func (rd *Readiness) MarkNotReady() {
	rd.isShuttingDown.Store(true)
}

// Livez answers while the process is serving. It does not depend on readiness: a process that is
// draining must stay alive until it has finished.
func Livez(w http.ResponseWriter, _ *http.Request) {
	_ = handlers.JSON(w, http.StatusOK, map[string]string{"status": "ok"}, handlers.JSONOptions{})
}

// Readyz runs every check, on every request, and answers 200 when all pass.
func (rd *Readiness) Readyz(w http.ResponseWriter, r *http.Request) {
	if rd.answerIfShuttingDown(w) {
		return
	}
	failed := rd.runChecks(r.Context())
	// MarkNotReady can run while the checks do: a probe in flight then gets shutting_down, not a stale answer.
	if rd.answerIfShuttingDown(w) {
		return
	}
	if len(failed) > 0 {
		writeNotReady(w, r, failed)
		return
	}
	_ = handlers.JSON(w, http.StatusOK, map[string]string{"status": "ready"}, handlers.JSONOptions{})
}

// answerIfShuttingDown writes 503 server.shutting_down once MarkNotReady has run, and reports whether it did.
func (rd *Readiness) answerIfShuttingDown(w http.ResponseWriter) bool {
	if !rd.isShuttingDown.Load() {
		return false
	}
	handlers.WriteShuttingDown(w)
	return true
}

// runChecks starts all checks together, so the probe answers within 2 s however many are registered.
func (rd *Readiness) runChecks(ctx context.Context) []failedCheck {
	rd.mu.RLock()
	checks := rd.checks // checks are only appended, so the elements read here never change
	rd.mu.RUnlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	errs := make([]error, len(checks))
	var wg sync.WaitGroup
	for i, c := range checks {
		wg.Go(func() { errs[i] = runWithin(ctx, c.check) })
	}
	wg.Wait()

	var failed []failedCheck
	for i, err := range errs {
		if err != nil {
			failed = append(failed, failedCheck{name: checks[i].name, err: err})
		}
	}
	return failed
}

// runWithin gives up on a check when ctx ends, even if the check ignores ctx, so a hung dependency
// can't hang the probe. A panic in the check counts as a failure; it runs outside the recover middleware.
func runWithin(ctx context.Context, check ReadinessCheck) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("check panicked: %v", p)
			}
		}()
		done <- check(ctx)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// writeNotReady names the failing checks to the client and logs each error, which the client never sees.
func writeNotReady(w http.ResponseWriter, r *http.Request, failed []failedCheck) {
	log := logger.FromContext(r.Context())
	names := make([]string, len(failed))
	for i, f := range failed {
		log.Warn("readiness check failed", zap.String("check", f.name), zap.Error(f.err))
		names[i] = f.name
	}
	handlers.WriteProblem(w, http.StatusServiceUnavailable, "server.not_ready", "Not ready: "+strings.Join(names, ", ")+".")
}
