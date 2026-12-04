// Package middleware holds the HTTP middleware the router composes around its handlers.
package middleware

import (
	"net/http"
	"regexp"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/infra/logger"
)

// safeRequestID is what a client-sent request id must match to be reused: it ends up in
// log lines and response headers, so anything else could inject lines or headers.
var safeRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// RequestID gives every request an id. It reuses the X-Request-ID the client sent when that is safe
// and makes a new UUIDv7 otherwise. The id goes on the response header before the next handler runs,
// and on the request logger, so every line logged through logger.FromContext carries it.
func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !safeRequestID.MatchString(id) {
			id = uuid.Must(uuid.NewV7()).String()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(logger.With(r.Context(), logger.RequestID(id))))
	})
}
