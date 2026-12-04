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
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vessels", nil).WithContext(ctx)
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

func TestHandleAnswersEachKindWithItsOwnCodeDetailStatusAndHeaders(t *testing.T) {
	fields := []apperr.FieldError{{Field: "capacity_tonnes", Message: "must be positive"}}
	tests := []struct {
		name         string
		kind         error
		fields       []apperr.FieldError
		wantStatus   int
		wantTitle    string
		wantErrors   any // nil when the body must have no errors key
		wantHeader   string
		wantHeaderIs string
	}{
		{name: "not found", kind: apperr.ErrNotFound, wantStatus: 404, wantTitle: "Not Found"},
		{name: "conflict", kind: apperr.ErrConflict, wantStatus: 409, wantTitle: "Conflict"},
		{name: "validation lists its fields", kind: apperr.ErrValidation, fields: fields, wantStatus: 422, wantTitle: "Unprocessable Entity",
			wantErrors: []any{map[string]any{"field": "capacity_tonnes", "message": "must be positive"}}},
		{name: "validation without fields lists none", kind: apperr.ErrValidation, wantStatus: 422, wantTitle: "Unprocessable Entity",
			wantErrors: []any{}},
		{name: "precondition failed", kind: apperr.ErrPreconditionFailed, wantStatus: 412, wantTitle: "Precondition Failed"},
		{name: "unavailable asks to retry", kind: apperr.ErrUnavailable, wantStatus: 503, wantTitle: "Service Unavailable",
			wantHeader: "Retry-After", wantHeaderIs: "1"},
		{name: "unauthenticated challenges", kind: apperr.ErrUnauthenticated, wantStatus: 401, wantTitle: "Unauthorized",
			wantHeader: "WWW-Authenticate", wantHeaderIs: `ApiKey realm="gofloat"`},
		{name: "forbidden", kind: apperr.ErrForbidden, wantStatus: 403, wantTitle: "Forbidden"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			domainErr := &apperr.Error{Kind: tt.kind, Code: "domain.specific", Detail: "Written for the client.", Fields: tt.fields}

			rec, logs := handle(t, context.Background(), failWith(fmt.Errorf("service: %w", domainErr)))

			assert.Equal(t, tt.wantStatus, rec.Code)
			want := wantProblem(tt.wantStatus, tt.wantTitle, "domain.specific", "Written for the client.")
			if tt.wantErrors != nil {
				want["errors"] = tt.wantErrors
			}
			assert.Equal(t, want, problemBody(t, rec))
			if tt.wantHeader != "" {
				assert.Equal(t, tt.wantHeaderIs, rec.Header().Get(tt.wantHeader))
			}
			for _, name := range []string{"Retry-After", "WWW-Authenticate"} {
				if name != tt.wantHeader {
					assert.Empty(t, rec.Header().Get(name), "%s must be set only where it belongs", name)
				}
			}
			// Only the 5xx row is logged at error: a 4xx is the client's mistake.
			wantLines := 0
			if tt.wantStatus >= 500 {
				wantLines = 1
			}
			assert.Len(t, errorLines(logs), wantLines)
		})
	}
}

func TestHandleAnswersABareKindWithItsDefaultCodeAndNeverTheWrapText(t *testing.T) {
	tests := []struct {
		kind       error
		wantStatus int
		wantCode   string
	}{
		{apperr.ErrNotFound, 404, "resource.not_found"},
		{apperr.ErrConflict, 409, "resource.conflict"},
		{apperr.ErrValidation, 422, "validation.failed"},
		{apperr.ErrPreconditionFailed, 412, "precondition.failed"},
		{apperr.ErrUnavailable, 503, "server.unavailable"},
		{apperr.ErrUnauthenticated, 401, "auth.unauthenticated"},
		{apperr.ErrForbidden, 403, "auth.forbidden"},
	}
	for _, tt := range tests {
		t.Run(tt.wantCode, func(t *testing.T) {
			rec, _ := handle(t, context.Background(), failWith(fmt.Errorf("load vessel 42 from db: %w", tt.kind)))

			assert.Equal(t, tt.wantStatus, rec.Code)
			body := problemBody(t, rec)
			assert.Equal(t, tt.wantCode, body["code"])
			assert.NotEmpty(t, body["detail"])
			assert.NotContains(t, rec.Body.String(), "vessel 42")
			assert.NotContains(t, rec.Body.String(), "db")
		})
	}
}

func TestHandleAnswersAnUnknownErrorWithAGenericInternalProblemAndLogsTheCause(t *testing.T) {
	cause := "password authentication failed for user x"

	rec, logs := handle(t, context.Background(), failWith(errors.New(cause)))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	body := problemBody(t, rec)
	detail, _ := body["detail"].(string)
	assert.NotEmpty(t, detail)
	assert.Equal(t, wantProblem(500, "Internal Server Error", "internal", detail), body)
	assert.NotContains(t, rec.Body.String(), "password")
	lines := errorLines(logs)
	require.Len(t, lines, 1)
	assert.Equal(t, cause, lines[0].ContextMap()["error"])
	assert.Equal(t, requestID, lines[0].ContextMap()["request_id"], "the line must carry the request id of the context logger")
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
		{name: "overload is not logged", err: &handlers.HTTPError{Status: 503, Code: "server.overloaded", Detail: "Too many requests are running."}},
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

func TestHandleAnswers503WhenTheErrorComesAfterTheShutdownOrTheDeadline(t *testing.T) {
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
		name     string
		ctx      func(*testing.T) context.Context
		err      error
		wantCode string
	}{
		{"shutdown with a cancellation error", shutdownCtx, context.Canceled, "server.shutting_down"},
		{"shutdown wins over a domain error", shutdownCtx, apperr.ErrNotFound, "server.shutting_down"},
		{"shutdown is checked before the deadline", shutdownAndExpiredCtx, errors.New("boom"), "server.shutting_down"},
		{"deadline passed with an unrelated error", expiredCtx, errors.New("boom"), "request.timeout"},
		{"deadline passed wins over a domain error", expiredCtx, fmt.Errorf("find: %w", apperr.ErrNotFound), "request.timeout"},
		{"deadline passed by the clock before the context is cancelled", func(*testing.T) context.Context { return lateContext{context.Background()} },
			errors.New("boom"), "request.timeout"},
		{"read deadline error before the context deadline", liveCtx, fmt.Errorf("read body: %w", os.ErrDeadlineExceeded), "request.timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, logs := handle(t, tt.ctx(t), failWith(tt.err))

			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Equal(t, "1", rec.Header().Get("Retry-After"))
			assert.Equal(t, tt.wantCode, problemBody(t, rec)["code"])
			assert.Len(t, errorLines(logs), 1, "a 503 other than overload is logged once")
		})
	}
}

func TestHandleKeepsTheErrorsAnswerBeforeTheDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	rec, _ := handle(t, ctx, failWith(errors.New("boom")))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "internal", problemBody(t, rec)["code"])
	assert.Empty(t, rec.Header().Get("Retry-After"))
}

func TestHandleLeavesTheResponseToAHandlerThatReturnsNil(t *testing.T) {
	rec, logs := handle(t, context.Background(), func(w http.ResponseWriter, _ *http.Request) error {
		w.WriteHeader(http.StatusCreated)
		return nil
	})

	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Empty(t, rec.Body.String())
	assert.Zero(t, logs.Len())
}

func TestRouteProblemHandlersAnswerTheirOwnStatusAndCode(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
		wantTitle  string
		wantCode   string
	}{
		{"not found", handlers.NotFound, 404, "Not Found", "route.not_found"},
		{"method not allowed", handlers.MethodNotAllowed, 405, "Method Not Allowed", "route.method_not_allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			rec.Header().Set("X-Request-ID", requestID)

			tt.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/livez", nil))

			assert.Equal(t, tt.wantStatus, rec.Code)
			body := problemBody(t, rec)
			detail, _ := body["detail"].(string)
			assert.NotEmpty(t, detail)
			assert.Equal(t, wantProblem(tt.wantStatus, tt.wantTitle, tt.wantCode, detail), body)
		})
	}
}
