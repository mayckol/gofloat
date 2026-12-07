package handlers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/pkg/apperr"
)

const requestID = "req-1"

// handle runs fn through Handle on a request whose context is ctx and which already has an X-Request-ID,
// as the request id middleware leaves it. It returns the response and the log lines written.
func handle(t *testing.T, ctx context.Context, fn func(http.ResponseWriter, *http.Request) error) (*httptest.ResponseRecorder, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	ctx = logger.With(logger.WithContext(ctx, zap.New(core)), logger.RequestID(requestID))
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/vessels", nil)
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", requestID)

	handlers.Handle(fn).ServeHTTP(rec, req)

	return rec, logs
}

func failWith(err error) func(http.ResponseWriter, *http.Request) error {
	return func(http.ResponseWriter, *http.Request) error { return err }
}

func problemBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body is not one JSON object: %s", rec.Body)
	return body
}

// wantProblem is the body every problem must have.
func wantProblem(status int, title, code, detail string) map[string]any {
	return map[string]any{
		"type":       "about:blank",
		"title":      title,
		"status":     float64(status),
		"detail":     detail,
		"code":       code,
		"request_id": requestID,
	}
}

func errorLines(logs *observer.ObservedLogs) []observer.LoggedEntry {
	return logs.FilterLevelExact(zap.ErrorLevel).All()
}

// TestHandleAnswersEachKindWrappedOrBare checks every kind twice: as an *apperr.Error wrapped once,
// which answers with its own code, detail and fields, and as a bare kind under wrap text,
// which answers with the kind's default code and a generic detail, never the wrap text.
func TestHandleAnswersEachKindWrappedOrBare(t *testing.T) {
	fields := []apperr.FieldError{{Field: "capacity_tonnes", Message: "must be positive"}}
	tests := []struct {
		name         string
		kind         error
		wantStatus   int
		wantTitle    string
		wantCode     string // the default code of a bare kind
		wantDetail   string // the fixed generic detail of a bare kind
		wantHeader   string
		wantHeaderIs string
	}{
		{name: "not found", kind: apperr.ErrNotFound, wantStatus: 404, wantTitle: "Not Found", wantCode: "resource.not_found",
			wantDetail: "The resource was not found."},
		{name: "conflict", kind: apperr.ErrConflict, wantStatus: 409, wantTitle: "Conflict", wantCode: "resource.conflict",
			wantDetail: "The request conflicts with the current state of the resource."},
		{name: "validation", kind: apperr.ErrValidation, wantStatus: 422, wantTitle: "Unprocessable Entity", wantCode: "validation.failed",
			wantDetail: "The request failed validation."},
		{name: "precondition failed", kind: apperr.ErrPreconditionFailed, wantStatus: 412, wantTitle: "Precondition Failed", wantCode: "precondition.failed",
			wantDetail: "The resource does not match the precondition of the request."},
		{name: "unavailable asks to retry", kind: apperr.ErrUnavailable, wantStatus: 503, wantTitle: "Service Unavailable", wantCode: "server.unavailable",
			wantDetail: "The service is temporarily unavailable. Retry the request.", wantHeader: "Retry-After", wantHeaderIs: "1"},
		{name: "unauthenticated challenges", kind: apperr.ErrUnauthenticated, wantStatus: 401, wantTitle: "Unauthorized", wantCode: "auth.unauthenticated",
			wantDetail: "Authentication is required.", wantHeader: "WWW-Authenticate", wantHeaderIs: `ApiKey realm="gofloat"`},
		{name: "forbidden", kind: apperr.ErrForbidden, wantStatus: 403, wantTitle: "Forbidden", wantCode: "auth.forbidden",
			wantDetail: "You are not allowed to do this."},
	}
	for _, tt := range tests {
		t.Run(tt.name+" wrapped", func(t *testing.T) {
			domainErr := &apperr.Error{Kind: tt.kind, Code: "domain.specific", Detail: "Written for the client.", Fields: fields}

			rec, logs := handle(t, context.Background(), failWith(fmt.Errorf("service: %w", domainErr)))

			assert.Equal(t, tt.wantStatus, rec.Code)
			want := wantProblem(tt.wantStatus, tt.wantTitle, "domain.specific", "Written for the client.")
			if tt.wantStatus == http.StatusUnprocessableEntity {
				want["errors"] = []any{map[string]any{"field": "capacity_tonnes", "message": "must be positive"}}
			}
			assert.Equal(t, want, problemBody(t, rec), "only a 422 lists the fields")
			assertKindHeadersAndLogs(t, rec, logs, tt.wantStatus, tt.wantHeader, tt.wantHeaderIs)
		})
		t.Run(tt.name+" bare", func(t *testing.T) {
			rec, logs := handle(t, context.Background(), failWith(fmt.Errorf("load vessel 42 from db: %w", tt.kind)))

			assert.Equal(t, tt.wantStatus, rec.Code)
			want := wantProblem(tt.wantStatus, tt.wantTitle, tt.wantCode, tt.wantDetail)
			if tt.wantStatus == http.StatusUnprocessableEntity {
				want["errors"] = []any{}
			}
			assert.Equal(t, want, problemBody(t, rec), "a 422 with no fields lists none")
			assert.NotContains(t, rec.Body.String(), "vessel 42")
			assert.NotContains(t, rec.Body.String(), "db")
			assertKindHeadersAndLogs(t, rec, logs, tt.wantStatus, tt.wantHeader, tt.wantHeaderIs)
		})
	}
}

// assertKindHeadersAndLogs checks that only the header of the status is set and that only a 5xx is logged at error:
// a 4xx is the client's mistake.
func assertKindHeadersAndLogs(t *testing.T, rec *httptest.ResponseRecorder, logs *observer.ObservedLogs, status int, header, value string) {
	t.Helper()
	for _, name := range []string{"Retry-After", "WWW-Authenticate"} {
		want := ""
		if name == header {
			want = value
		}
		assert.Equal(t, want, rec.Header().Get(name), "%s must be set only where it belongs", name)
	}
	wantLines := 0
	if status >= 500 {
		wantLines = 1
	}
	assert.Len(t, errorLines(logs), wantLines)
}

// TestAuthWritersAnswerTheirProblemWithOnlyTheHeaderOfTheirStatus covers the writers the authentication
// middleware answers with outside Handle: the 401 is the same as ErrUnauthenticated's, and the 503 asks to
// retry without a challenge, so a client never takes a key that could not be checked for a bad one.
func TestAuthWritersAnswerTheirProblemWithOnlyTheHeaderOfTheirStatus(t *testing.T) {
	tests := []struct {
		name         string
		write        func(http.ResponseWriter)
		wantStatus   int
		wantTitle    string
		wantCode     string
		wantDetail   string
		wantHeader   string
		wantHeaderIs string
	}{
		{name: "unauthenticated challenges", write: handlers.WriteUnauthenticated, wantStatus: 401, wantTitle: "Unauthorized",
			wantCode: "auth.unauthenticated", wantDetail: "Authentication is required.", wantHeader: "WWW-Authenticate", wantHeaderIs: `ApiKey realm="gofloat"`},
		{name: "auth unavailable asks to retry", write: handlers.WriteAuthUnavailable, wantStatus: 503, wantTitle: "Service Unavailable",
			wantCode: "auth.unavailable", wantDetail: "The service cannot check API keys right now. Retry the request.", wantHeader: "Retry-After", wantHeaderIs: "1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Header().Set("X-Request-ID", requestID)

			tt.write(rec)

			assert.Equal(t, tt.wantStatus, rec.Code)
			assert.Equal(t, wantProblem(tt.wantStatus, tt.wantTitle, tt.wantCode, tt.wantDetail), problemBody(t, rec))
			for _, name := range []string{"Retry-After", "WWW-Authenticate"} {
				want := ""
				if name == tt.wantHeader {
					want = tt.wantHeaderIs
				}
				assert.Equal(t, want, rec.Header().Get(name), "%s must be set only where it belongs", name)
			}
		})
	}
}

func TestHandleAnswersAnErrorThatWrapsTwoKindsTheSameWayEveryTime(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"two bare kinds: the first in the kind table", errors.Join(apperr.ErrConflict, apperr.ErrNotFound), 404, "resource.not_found"},
		{"two bare kinds in the other order", errors.Join(apperr.ErrNotFound, apperr.ErrConflict), 404, "resource.not_found"},
		{"an apperr.Error: its own kind and text win over a bare kind",
			errors.Join(apperr.ErrNotFound, &apperr.Error{Kind: apperr.ErrConflict, Code: "domain.specific", Detail: "Written for the client."}),
			409, "domain.specific"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Ranging over a map picks a kind at random; twenty calls make a flaky answer show.
			for range 20 {
				rec, _ := handle(t, context.Background(), failWith(tt.err))

				require.Equal(t, tt.wantStatus, rec.Code)
				require.Equal(t, tt.wantCode, problemBody(t, rec)["code"])
			}
		})
	}
}

func TestHandleAnswersAnUnknownErrorWithAGenericInternalProblemAndLogsTheCause(t *testing.T) {
	cause := "password authentication failed for user x"

	rec, logs := handle(t, context.Background(), failWith(errors.New(cause)))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, wantProblem(500, "Internal Server Error", "internal", "An internal error occurred."), problemBody(t, rec))
	lines := errorLines(logs)
	require.Len(t, lines, 1)
	assert.Equal(t, cause, lines[0].ContextMap()["error"])
	assert.Equal(t, requestID, lines[0].ContextMap()["request_id"], "the line must carry the request id of the context logger")
}

func TestHandleLeavesAStartedResponseAsSentAndLogsTheLateError(t *testing.T) {
	writeThenFail := func(w http.ResponseWriter, _ *http.Request) error {
		if err := handlers.JSON(w, http.StatusCreated, map[string]string{"id": "v1"}, handlers.JSONOptions{}); err != nil {
			return err
		}
		return errors.New("client went away")
	}

	rec, logs := handle(t, context.Background(), writeThenFail)

	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, `{"id":"v1"}`+"\n", rec.Body.String(), "no problem body may follow the response")
	lines := errorLines(logs)
	require.Len(t, lines, 1)
	assert.Equal(t, "client went away", lines[0].ContextMap()["error"])
	assert.Equal(t, requestID, lines[0].ContextMap()["request_id"])
}

func TestHandleAnswersAnHTTPErrorWithItsOwnStatusAndCode(t *testing.T) {
	tests := []struct {
		name       string
		err        *handlers.HTTPError
		wantLogged bool
	}{
		{name: "bad request", err: &handlers.HTTPError{Status: 400, Code: "request.malformed", Detail: "The body is not valid JSON.", Err: errors.New("invalid character 'x'")}},
		{name: "body too large", err: &handlers.HTTPError{Status: 413, Code: "request.too_large", Detail: "The body is too large."}},
		{name: "a server fault is logged", err: &handlers.HTTPError{Status: 502, Code: "upstream.failed", Detail: "The upstream failed.", Err: errors.New("dial tcp 10.0.0.5: refused")},
			wantLogged: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, logs := handle(t, context.Background(), failWith(fmt.Errorf("decode: %w", tt.err)))

			assert.Equal(t, tt.err.Status, rec.Code)
			assert.Equal(t, wantProblem(tt.err.Status, http.StatusText(tt.err.Status), tt.err.Code, tt.err.Detail), problemBody(t, rec))
			if tt.wantLogged {
				assert.Len(t, errorLines(logs), 1)
				return
			}
			assert.Empty(t, errorLines(logs))
		})
	}
}

// lateContext has a deadline the clock has passed, but its timer has not cancelled it yet.
type lateContext struct{ context.Context }

func (lateContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

func TestHandleAnswers503OnlyWhenTheErrorComesAfterTheShutdownOrTheDeadline(t *testing.T) {
	shutdownCtx := func(t *testing.T) context.Context {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(handlers.ErrShuttingDown)
		return ctx
	}
	expiredCtx := func(t *testing.T) context.Context {
		ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		t.Cleanup(cancel)
		return ctx
	}
	liveCtx := func(t *testing.T) context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		t.Cleanup(cancel)
		return ctx
	}
	// The shutdown cancelled the context first and the deadline had passed too.
	shutdownAndExpiredCtx := func(t *testing.T) context.Context {
		ctx, cancel := context.WithDeadline(shutdownCtx(t), time.Now().Add(-time.Second))
		t.Cleanup(cancel)
		return ctx
	}
	tests := []struct {
		name       string
		ctx        func(*testing.T) context.Context
		err        error
		wantStatus int
		wantCode   string
	}{
		{"shutdown with a cancellation error", shutdownCtx, context.Canceled, 503, "server.shutting_down"},
		{"shutdown wins over a domain error", shutdownCtx, apperr.ErrNotFound, 503, "server.shutting_down"},
		{"shutdown is checked before the deadline", shutdownAndExpiredCtx, errors.New("boom"), 503, "server.shutting_down"},
		{"deadline passed with an unrelated error", expiredCtx, errors.New("boom"), 503, "request.timeout"},
		{"deadline passed wins over a domain error", expiredCtx, fmt.Errorf("find: %w", apperr.ErrNotFound), 503, "request.timeout"},
		{"deadline passed by the clock before the context is cancelled", func(*testing.T) context.Context { return lateContext{context.Background()} },
			errors.New("boom"), 503, "request.timeout"},
		{"read deadline error before the context deadline", liveCtx, fmt.Errorf("read body: %w", os.ErrDeadlineExceeded), 503, "request.timeout"},
		{"an error before the deadline keeps its own answer", liveCtx, errors.New("boom"), 500, "internal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, logs := handle(t, tt.ctx(t), failWith(tt.err))

			assert.Equal(t, tt.wantStatus, rec.Code)
			wantRetryAfter := ""
			if tt.wantStatus == http.StatusServiceUnavailable {
				wantRetryAfter = "1"
			}
			assert.Equal(t, wantRetryAfter, rec.Header().Get("Retry-After"))
			assert.Equal(t, tt.wantCode, problemBody(t, rec)["code"])
			assert.Len(t, errorLines(logs), 1, "a 5xx other than overload is logged once")
		})
	}
}
