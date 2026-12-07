package handlers

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// Handle adapts a handler that returns an error to an http.HandlerFunc.
// A returned error becomes a problem+json response; a handler that returns nil has written its own response.
// An error returned after the response has started is only logged: the client keeps what was sent.
// A 503 request.timeout answer is counted in the http.rejected counter of the request context.
func Handle(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		started := &startTrackingWriter{ResponseWriter: w}
		err := fn(started, r)
		if err == nil {
			return
		}
		if started.hasStarted {
			logger.FromContext(r.Context()).Error("request failed after the response started", zap.Error(err))
			return
		}
		p := classify(r, err)
		logServerError(r, p, err)
		writeKnown(w, p)
		countTimeout(r, p)
	}
}

// countTimeout counts a 503 request.timeout answer in http.rejected. Any other answer is not a rejection.
func countTimeout(r *http.Request, p problem) {
	if p.code != timeoutProblem.code {
		return
	}
	CountRejected(r.Context(), p.code)
}

// problemRules are tried in order; the first that recognises the error decides the answer.
var problemRules = []func(r *http.Request, err error) (problem, bool){
	ruleShutdown,
	ruleDeadline,
	ruleKind,
	ruleHTTPError,
}

func classify(r *http.Request, err error) problem {
	for _, rule := range problemRules {
		if p, ok := rule(r, err); ok {
			return p
		}
	}
	return internalProblem
}

func ruleShutdown(r *http.Request, _ error) (problem, bool) {
	return shuttingDownProblem, errors.Is(context.Cause(r.Context()), ErrShuttingDown)
}

func ruleDeadline(r *http.Request, err error) (problem, bool) {
	return timeoutProblem, deadlinePassed(r.Context(), err)
}

// deadlinePassed reads the clock as well as ctx.Err() because a body read can fail
// a moment before the context is cancelled.
func deadlinePassed(ctx context.Context, err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	deadline, hasDeadline := ctx.Deadline()
	return hasDeadline && time.Until(deadline) <= 0
}

// ruleKind answers an error that holds a kind. An *apperr.Error speaks for itself, and its own Kind
// decides the status; a bare kind gets the default code and a fixed detail, never err.Error().
// An error that wraps several kinds is answered the same way every time.
func ruleKind(_ *http.Request, err error) (problem, bool) {
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		if p, ok := problemOfKind(appErr.Kind); ok {
			return withOwnText(p, appErr), true
		}
	}
	return problemOfKind(err)
}

// problemOfKind returns the default problem of the first kind in kindProblems that err holds.
func problemOfKind(err error) (problem, bool) {
	for _, kp := range kindProblems {
		if errors.Is(err, kp.kind) {
			return kp.problem, true
		}
	}
	return problem{}, false
}

func withOwnText(p problem, appErr *apperr.Error) problem {
	if appErr.Code != "" {
		p.code = appErr.Code
	}
	if appErr.Detail != "" {
		p.detail = appErr.Detail
	}
	p.fields = appErr.Fields
	return p
}

func ruleHTTPError(_ *http.Request, err error) (problem, bool) {
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) {
		return problem{}, false
	}
	return problem{status: httpErr.Status, code: httpErr.Code, detail: httpErr.Detail}, true
}

// startTrackingWriter records whether the status or any body byte has been written.
type startTrackingWriter struct {
	http.ResponseWriter
	hasStarted bool
}

func (w *startTrackingWriter) WriteHeader(status int) {
	w.hasStarted = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *startTrackingWriter) Write(body []byte) (int, error) {
	w.hasStarted = true
	return w.ResponseWriter.Write(body)
}

// Unwrap lets http.ResponseController reach the real connection, for example to set a read deadline.
func (w *startTrackingWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// logServerError writes the one error line a 5xx gets, with the cause the client never sees.
func logServerError(r *http.Request, p problem, err error) {
	if p.status < http.StatusInternalServerError {
		return
	}
	logger.FromContext(r.Context()).Error("request failed",
		zap.Int("status", p.status),
		zap.String("code", p.code),
		zap.Error(err),
	)
}
