package middleware

import (
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// Recover turns a panic in a later handler into a 500 problem+json and one error log line.
// It must be the outermost middleware, so it also covers the ones after it; that is why it reads the
// request id from the X-Request-ID response header and not from the context, which has none yet.
// A panic with http.ErrAbortHandler is raised again: it is how a handler aborts a response on purpose.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tracked := &startedWriter{ResponseWriter: w}
		defer func() {
			panicValue := recover()
			if panicValue == nil {
				return
			}
			if err, ok := panicValue.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(panicValue)
			}
			answerPanic(tracked, r, panicValue)
		}()
		next.ServeHTTP(tracked, r)
	})
}

// answerPanic logs the panic with its stack and, when the response has not started, answers 500.
// The panic value and the stack are only logged: they never reach the client.
func answerPanic(w *startedWriter, r *http.Request, panicValue any) {
	id := w.Header().Get("X-Request-ID")
	if id == "" {
		id = uuid.Must(uuid.NewV7()).String()
		w.Header().Set("X-Request-ID", id)
	}
	logger.FromContext(r.Context()).Error("panic recovered",
		logger.RequestID(id),
		zap.String("panic", fmt.Sprint(panicValue)),
		zap.String("stack", string(debug.Stack())),
	)
	if w.hasStarted {
		return
	}
	handlers.WriteProblem(w, http.StatusInternalServerError, "internal", "An internal error occurred.")
}

// startedWriter remembers whether the response has started, because a second status or a
// problem body written after that would corrupt it.
type startedWriter struct {
	http.ResponseWriter
	hasStarted bool
}

func (w *startedWriter) WriteHeader(status int) {
	w.hasStarted = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *startedWriter) Write(body []byte) (int, error) {
	w.hasStarted = true
	return w.ResponseWriter.Write(body)
}

// Unwrap lets http.ResponseController reach the real connection, for example to set a read deadline.
func (w *startedWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
