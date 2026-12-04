package middleware

import (
	"context"
	"errors"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/logger"
)

// Timeout gives every request its own deadline of d, counted from the moment it enters.
// The deadline goes on the request context and on the connection as its read deadline,
// because reading a body does not honour the context. The middleware writes no response:
// handlers.Handle answers 503 request.timeout when a handler returns an error after the deadline.
func Timeout(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			deadline := time.Now().Add(d)
			ctx, cancel := context.WithDeadline(r.Context(), deadline)
			defer cancel()

			setReadDeadline(ctx, w, deadline)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// setReadDeadline ignores a writer that has no connection behind it (httptest recorders):
// the context deadline still applies. Any other failure is logged and the request goes on.
func setReadDeadline(ctx context.Context, w http.ResponseWriter, deadline time.Time) {
	err := http.NewResponseController(w).SetReadDeadline(deadline)
	if err == nil || errors.Is(err, http.ErrNotSupported) {
		return
	}
	logger.FromContext(ctx).Warn("set read deadline failed", zap.Error(err))
}
