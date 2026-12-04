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
func Handle(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := fn(w, r)
		if err == nil {
			return
		}
		p := classify(r, err)
		logServerError(r, p, err)
		WriteProblem(w, p.status, p.code, p.detail, p.fields...)
	}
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

// ruleKind answers an error that holds a kind. An *apperr.Error speaks for itself;
// a bare kind gets the default code and a fixed detail, never err.Error().
func ruleKind(_ *http.Request, err error) (problem, bool) {
	for kind, p := range kindProblems {
		if !errors.Is(err, kind) {
			continue
		}
		var appErr *apperr.Error
		if errors.As(err, &appErr) {
			p = withOwnText(p, appErr)
		}
		return p, true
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

// logServerError writes the one error line a 5xx gets, with the cause the client never sees.
// An overloaded server sheds load on purpose, so it logs nothing.
func logServerError(r *http.Request, p problem, err error) {
	if p.status < http.StatusInternalServerError || p.code == "server.overloaded" {
		return
	}
	logger.FromContext(r.Context()).Error("request failed",
		zap.Int("status", p.status),
		zap.String("code", p.code),
		zap.Error(err),
	)
}
