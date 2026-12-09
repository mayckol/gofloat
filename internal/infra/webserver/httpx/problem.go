// Package httpx holds what every HTTP handler shares: the problem+json writer, the Handle adapter
// that turns a returned error into a problem, and the helpers that read and write bodies.
package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/mayckol/gofloat/pkg/apperr"
)

// ErrShuttingDown is the cause the server cancels its base context with when it stops
// waiting for in-flight requests. Handle answers 503 server.shutting_down when it sees it.
var ErrShuttingDown = errors.New("server shutting down")

// HTTPError is an error that belongs to HTTP itself, such as a malformed body.
// It carries its own status, code and detail; Err is the cause, which is logged and never sent.
type HTTPError struct {
	Status int
	Code   string
	Detail string
	Err    error
}

func (e *HTTPError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Detail)
	}
	return fmt.Sprintf("%d %s: %s: %v", e.Status, e.Code, e.Detail, e.Err)
}

func (e *HTTPError) Unwrap() error {
	return e.Err
}

// problem is what Handle decided to answer.
type problem struct {
	status int
	code   string
	detail string
	fields []apperr.FieldError
	// retryAfter asks the client to retry in a second, on a status that does not always carry Retry-After.
	retryAfter bool
}

type kindProblem struct {
	kind    error
	problem problem
}

// kindProblems gives the status of every kind, and the default code and detail that an *apperr.Error
// of that kind may override. It is a slice, not a map, so an error that wraps two kinds is always
// answered with the first of them in this list.
var kindProblems = []kindProblem{
	{apperr.ErrNotFound, problem{status: http.StatusNotFound, code: "resource.not_found", detail: "The resource was not found."}},
	{apperr.ErrInProgress, problem{status: http.StatusConflict, code: "request.in_progress", detail: "The same request is still running. Retry it shortly.", retryAfter: true}},
	{apperr.ErrConflict, problem{status: http.StatusConflict, code: "resource.conflict", detail: "The request conflicts with the current state of the resource."}},
	{apperr.ErrValidation, problem{status: http.StatusUnprocessableEntity, code: "validation.failed", detail: "The request failed validation."}},
	{apperr.ErrPreconditionFailed, problem{status: http.StatusPreconditionFailed, code: "precondition.failed", detail: "The resource does not match the precondition of the request."}},
	{apperr.ErrUnavailable, problem{status: http.StatusServiceUnavailable, code: "server.unavailable", detail: "The service is temporarily unavailable. Retry the request."}},
	{apperr.ErrUnauthenticated, unauthenticatedProblem},
	{apperr.ErrForbidden, forbiddenProblem},
}

var (
	internalProblem        = problem{status: http.StatusInternalServerError, code: "internal", detail: "An internal error occurred."}
	timeoutProblem         = problem{status: http.StatusServiceUnavailable, code: "request.timeout", detail: "The request took too long. Retry it."}
	shuttingDownProblem    = problem{status: http.StatusServiceUnavailable, code: "server.shutting_down", detail: "The server is shutting down. Retry the request."}
	overloadedProblem      = problem{status: http.StatusServiceUnavailable, code: "server.overloaded", detail: "The server is busy. Retry the request."}
	unauthenticatedProblem = problem{status: http.StatusUnauthorized, code: "auth.unauthenticated", detail: "Authentication is required."}
	forbiddenProblem       = problem{status: http.StatusForbidden, code: "auth.forbidden", detail: "You are not allowed to do this."}
	authUnavailableProblem = problem{status: http.StatusServiceUnavailable, code: "auth.unavailable", detail: "The service cannot check API keys right now. Retry the request."}
)

type responseHeader struct {
	name  string
	value string
}

// statusHeaders are the headers a status must carry.
var statusHeaders = map[int]responseHeader{
	http.StatusUnauthorized:       {name: "WWW-Authenticate", value: `ApiKey realm="gofloat"`},
	http.StatusServiceUnavailable: {name: "Retry-After", value: "1"},
}

type problemBody struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail"`
	Code      string `json:"code"`
	RequestID string `json:"request_id"`
}

// validationProblemBody is the body of a 422, the only status that lists fields.
type validationProblemBody struct {
	problemBody
	Errors []apperr.FieldError `json:"errors"`
}

// WriteProblem writes an application/problem+json response.
// The request_id is the X-Request-ID response header, so it works outside the request id middleware's context.
// Only a 422 lists fields; it lists none when fields is empty.
func WriteProblem(w http.ResponseWriter, status int, code, detail string, fields ...apperr.FieldError) {
	body := problemBody{
		Type:      "about:blank",
		Title:     http.StatusText(status),
		Status:    status,
		Detail:    detail,
		Code:      code,
		RequestID: w.Header().Get("X-Request-ID"),
	}
	var payload any = body
	if status == http.StatusUnprocessableEntity {
		payload = validationProblemBody{problemBody: body, Errors: nonNil(fields)}
	}

	w.Header().Set("Content-Type", "application/problem+json")
	if header, ok := statusHeaders[status]; ok {
		w.Header().Set(header.name, header.value)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// WriteInternal answers 500 internal with the generic detail, for code that answers outside Handle.
func WriteInternal(w http.ResponseWriter) {
	writeKnown(w, internalProblem)
}

// WriteShuttingDown answers 503 server.shutting_down, for code that answers outside Handle.
func WriteShuttingDown(w http.ResponseWriter) {
	writeKnown(w, shuttingDownProblem)
}

// WriteOverloaded answers 503 server.overloaded, for code that answers outside Handle.
func WriteOverloaded(w http.ResponseWriter) {
	writeKnown(w, overloadedProblem)
}

// WriteUnauthenticated answers 401 auth.unauthenticated with the one generic detail, for code that answers outside Handle.
func WriteUnauthenticated(w http.ResponseWriter) {
	writeKnown(w, unauthenticatedProblem)
}

// WriteForbidden answers 403 auth.forbidden, for code that answers outside Handle.
func WriteForbidden(w http.ResponseWriter) {
	writeKnown(w, forbiddenProblem)
}

// WriteAuthUnavailable answers 503 auth.unavailable, for a key that cannot be checked until the key list is fresh again.
func WriteAuthUnavailable(w http.ResponseWriter) {
	writeKnown(w, authUnavailableProblem)
}

func writeKnown(w http.ResponseWriter, p problem) {
	if p.retryAfter {
		w.Header().Set("Retry-After", "1")
	}
	WriteProblem(w, p.status, p.code, p.detail, p.fields...)
}

// nonNil makes an empty list encode as [] and not null.
func nonNil(fields []apperr.FieldError) []apperr.FieldError {
	if fields == nil {
		return []apperr.FieldError{}
	}
	return fields
}

// NotFound answers a path no route matches.
func NotFound(w http.ResponseWriter, _ *http.Request) {
	WriteProblem(w, http.StatusNotFound, "route.not_found", "No route matches this path.")
}

// MethodNotAllowed answers a known path called with a method it does not serve.
func MethodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	WriteProblem(w, http.StatusMethodNotAllowed, "route.method_not_allowed", "This method is not allowed for this path.")
}
