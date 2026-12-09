//go:build integration

package webserver_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// start serves a server on a free loopback port until the test ends and returns its address.
func start(t *testing.T, opts webserver.Options) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	opts.Listener = listener
	srv := webserver.New(opts)
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() { _ = srv.Close() })
	return listener.Addr().String()
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// reply is what readResponse read: the response's body is already read and closed.
type reply struct {
	status int
	header http.Header
	body   map[string]any
}

// readResponse reads one response from conn and fails the test if it does not arrive within limit.
func readResponse(t *testing.T, conn net.Conn, limit time.Duration) reply {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(limit)))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "no response within %s", limit)
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	return reply{status: resp.StatusCode, header: resp.Header, body: body}
}

func TestABodyStillArrivingAtTheDeadlineGets503AndFreesTheSlot(t *testing.T) {
	opts := testOptions(func(r chi.Router) {
		r.Post("/echo", handlers.Handle(echoRoute))
		r.Get("/ok", okRoute)
	})
	opts.RequestTimeout = 200 * time.Millisecond
	opts.MaxInFlight = 1
	// A real tracer: its response writer must still let the read deadline reach the connection.
	opts.TracerProvider = sdktrace.NewTracerProvider()
	addr := start(t, opts)

	// The headers promise 100 bytes; 10 arrive and the client goes quiet.
	conn := dial(t, addr)
	_, err := io.WriteString(conn, "POST /api/v1/echo HTTP/1.1\r\nHost: gofloat\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"name\": \"")
	require.NoError(t, err)

	timedOut := readResponse(t, conn, 2*time.Second)

	assert.Equal(t, http.StatusServiceUnavailable, timedOut.status)
	assert.Equal(t, "1", timedOut.header.Get("Retry-After"))
	assert.Equal(t, "request.timeout", timedOut.body["code"])

	next := dial(t, addr)
	_, err = io.WriteString(next, "GET /api/v1/ok HTTP/1.1\r\nHost: gofloat\r\n\r\n")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, readResponse(t, next, 2*time.Second).status, "the slot of the timed-out request was not freed")
}

// A request that outlives its deadline must not poison the keep-alive connection it ran on:
// the next request on it starts with a live context.
func TestARequestThatTimesOutLeavesItsConnectionUsable(t *testing.T) {
	waitForContext := func(w http.ResponseWriter, r *http.Request) error {
		<-r.Context().Done()
		return r.Context().Err()
	}
	decodeThenWait := func(w http.ResponseWriter, r *http.Request) error {
		var body echoBody
		if err := handlers.Decode(r, &body); err != nil {
			return err
		}
		if err := handlers.ValidationError(echoSchema.Validate(&body)); err != nil {
			return err
		}
		return waitForContext(w, r)
	}
	liveContext := func(w http.ResponseWriter, r *http.Request) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		return handlers.JSON(w, http.StatusOK, map[string]string{"status": "fine"}, handlers.JSONOptions{})
	}
	body := `{"name": "ship"}`
	tests := []struct {
		name    string
		request string
	}{
		{"request without a body", "GET /api/v1/slow HTTP/1.1\r\nHost: gofloat\r\n\r\n"},
		{
			"request with a complete body",
			"POST /api/v1/slow-post HTTP/1.1\r\nHost: gofloat\r\nContent-Type: application/json\r\nContent-Length: 16\r\n\r\n" + body,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := testOptions(func(r chi.Router) {
				r.Get("/slow", handlers.Handle(waitForContext))
				r.Post("/slow-post", handlers.Handle(decodeThenWait))
				r.Get("/live", handlers.Handle(liveContext))
			})
			opts.RequestTimeout = 100 * time.Millisecond
			conn := dial(t, start(t, opts))

			_, err := io.WriteString(conn, tt.request)
			require.NoError(t, err)
			timedOut := readResponse(t, conn, 2*time.Second)
			require.Equal(t, http.StatusServiceUnavailable, timedOut.status)
			require.Equal(t, "request.timeout", timedOut.body["code"])

			_, err = io.WriteString(conn, "GET /api/v1/live HTTP/1.1\r\nHost: gofloat\r\n\r\n")
			require.NoError(t, err)
			next := readResponse(t, conn, 2*time.Second)

			assert.Equal(t, http.StatusOK, next.status, "the connection's context was cancelled by the first request's deadline")
		})
	}
}

func TestServeReturnsNilAfterAStopAndTheErrorOfAFailingListener(t *testing.T) {
	tests := []struct {
		name    string
		stop    func(srv *webserver.Server, listener net.Listener) error
		wantErr bool
	}{
		{"after Shutdown", func(srv *webserver.Server, _ net.Listener) error { return srv.Shutdown(t.Context()) }, false},
		{"after Close", func(srv *webserver.Server, _ net.Listener) error { return srv.Close() }, false},
		{"when the listener fails", func(_ *webserver.Server, listener net.Listener) error { return listener.Close() }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			opts := testOptions(nil)
			opts.Listener = listener
			srv := webserver.New(opts)
			result := make(chan error, 1)
			go func() { result <- srv.Serve() }()

			require.NoError(t, tt.stop(srv, listener))

			select {
			case err := <-result:
				if tt.wantErr {
					assert.Error(t, err)
					return
				}
				assert.NoError(t, err)
			case <-time.After(5 * time.Second):
				require.FailNow(t, "Serve did not return")
			}
		})
	}
}
