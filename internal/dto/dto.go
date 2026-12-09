// Package dto holds the HTTP request and response shapes. A request parses and validates itself; a
// response writes itself. Every error they return is one handlers.Handle already answers, so a handler
// only returns it.
package dto

import "net/http"

// In is a request. Parse reads the path, query or body of r into it and validates it with its Zog schema.
type In interface {
	Parse(r *http.Request) error
}

// Out is a response. Send writes its status, headers and JSON body.
type Out interface {
	Send(w http.ResponseWriter) error
}

// NoContent is the 204 answer of a change that returns no body, such as a DELETE.
type NoContent struct{}

// Send implements Out.
func (NoContent) Send(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}
