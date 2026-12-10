// Package apperr holds the error kinds every layer shares and the error that carries a stable code.
// Only the HTTP layer turns a kind into a status.
package apperr

import "errors"

// The kinds of errors the layers hand upwards. Wrap them with %w, or build an *Error around one.
var (
	ErrNotFound           = errors.New("not found")
	ErrConflict           = errors.New("conflict")
	ErrValidation         = errors.New("validation failed")
	ErrPreconditionFailed = errors.New("precondition failed")
	ErrUnavailable        = errors.New("unavailable")
	ErrUnauthenticated    = errors.New("unauthenticated")
	ErrForbidden          = errors.New("forbidden")
	// ErrInProgress is a conflict with the same request still running: the client retries shortly.
	ErrInProgress = errors.New("in progress")
)

// FieldError says what is wrong with one field of a request body.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// Error is a domain error with a stable Code and a Detail written for the client.
// Kind decides the HTTP status; Fields is read for ErrValidation only.
type Error struct {
	Kind   error
	Code   string
	Detail string
	Fields []FieldError
}

func (e *Error) Error() string {
	if e.Code == "" {
		return e.Detail
	}
	return e.Code + ": " + e.Detail
}

// Unwrap lets errors.Is find the kind.
func (e *Error) Unwrap() error {
	return e.Kind
}
