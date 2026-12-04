package middleware

import (
	"net/http"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/mayckol/gofloat/internal/infra/logger"
)

// probePaths are the health probes: they are polled all the time, so their access lines are debug lines.
var probePaths = map[string]bool{
	"/livez":  true,
	"/readyz": true,
}

// AccessLog writes one "request" line per request, after the response, with the identity the
// handlers stored in the carrier it puts in the context. The line is written in a deferred step so a
// panicking handler still gets one; the panic itself is not recovered here.
func AccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, identity := logger.WithIdentity(r.Context())
		r = r.WithContext(ctx)
		recorded := &recordingWriter{ResponseWriter: w}
		hasReturned := false
		defer func() {
			fields := []zap.Field{
				zap.String("method", r.Method),
				zap.String("path", r.URL.Path),
				zap.Int("status", recorded.finalStatus(hasReturned)),
				zap.Int("bytes", recorded.bytes),
				zap.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			}
			writeAccessLine(r, append(fields, identity.Fields()...))
		}()
		next.ServeHTTP(recorded, r)
		hasReturned = true
	})
}

func writeAccessLine(r *http.Request, fields []zap.Field) {
	level := zapcore.InfoLevel
	if probePaths[r.URL.Path] {
		level = zapcore.DebugLevel
	}
	if line := logger.FromContext(r.Context()).Check(level, "request"); line != nil {
		line.Write(fields...)
	}
}

// recordingWriter records the status and the number of body bytes that were written.
type recordingWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

// WriteHeader records the first status only: net/http ignores any later one.
func (w *recordingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recordingWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(body)
	w.bytes += n
	return n, err
}

// Unwrap lets http.ResponseController reach the real connection, for example to set a read deadline.
func (w *recordingWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// finalStatus is the status that was written. When nothing was written, it is 200 for a handler that
// returned and 500 for one that panicked: the recover middleware will answer 500 after this line.
func (w *recordingWriter) finalStatus(hasHandlerReturned bool) int {
	if w.status != 0 {
		return w.status
	}
	if !hasHandlerReturned {
		return http.StatusInternalServerError
	}
	return http.StatusOK
}
