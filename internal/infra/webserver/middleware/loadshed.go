package middleware

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// LoadShed lets at most maxInFlight requests run at once. A request beyond that is answered
// 503 server.overloaded at once, without waiting and without reaching the handler. It logs nothing,
// so a flood of rejected requests does not multiply the log volume.
func LoadShed(maxInFlight int) func(http.Handler) http.Handler {
	slots := make(chan struct{}, maxInFlight)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				handlers.WriteProblem(w, http.StatusServiceUnavailable, "server.overloaded", "The server is busy. Retry the request.")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
