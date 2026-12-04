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

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// echoBody is the request type of the route that reads a body.
type echoBody struct {
	Name string `json:"name" zog:"name"`
}

func (echoBody) Schema() *z.StructSchema {
	return z.Struct(z.Shape{"Name": z.String().Required()})
}

func echoRoute(w http.ResponseWriter, r *http.Request) error {
	var body echoBody
	if err := handlers.Decode(r, &body); err != nil {
		return err
	}
	return handlers.JSON(w, http.StatusOK, body, handlers.JSONOptions{})
}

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

// readResponse reads one response from conn and fails the test if it does not arrive within limit.
func readResponse(t *testing.T, conn net.Conn, limit time.Duration) (*http.Response, map[string]any) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(limit)))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "no response within %s", limit)
	defer resp.Body.Close()
	var body map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	return resp, body
}

// expectClosed fails the test unless the server closes conn within limit.
func expectClosed(t *testing.T, conn net.Conn, limit time.Duration) {
	t.Helper()
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(limit)))
	_, err := conn.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF, "the server did not close the connection within %s", limit)
}

func TestABodyStillArrivingAtTheDeadlineGets503AndFreesTheSlot(t *testing.T) {
	opts := testOptions(func(r chi.Router) {
		r.Post("/echo", handlers.Handle(echoRoute))
		r.Get("/ok", okRoute)
	})
	opts.RequestTimeout = 200 * time.Millisecond
	opts.MaxInFlight = 1
	addr := start(t, opts)

	// The headers promise 100 bytes; 10 arrive and the client goes quiet.
	conn := dial(t, addr)
	_, err := io.WriteString(conn, "POST /api/v1/echo HTTP/1.1\r\nHost: gofloat\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"name\": \"")
	require.NoError(t, err)

	resp, body := readResponse(t, conn, 2*time.Second)

	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, "1", resp.Header.Get("Retry-After"))
	assert.Equal(t, "request.timeout", body["code"])

	next := dial(t, addr)
	_, err = io.WriteString(next, "GET /api/v1/ok HTTP/1.1\r\nHost: gofloat\r\n\r\n")
	require.NoError(t, err)
	nextResp, _ := readResponse(t, next, 2*time.Second)
	assert.Equal(t, http.StatusOK, nextResp.StatusCode, "the slot of the timed-out request was not freed")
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
			resp, respBody := readResponse(t, conn, 2*time.Second)
			require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
			require.Equal(t, "request.timeout", respBody["code"])

			_, err = io.WriteString(conn, "GET /api/v1/live HTTP/1.1\r\nHost: gofloat\r\n\r\n")
			require.NoError(t, err)
			next, _ := readResponse(t, conn, 2*time.Second)

			assert.Equal(t, http.StatusOK, next.StatusCode, "the connection's context was cancelled by the first request's deadline")
		})
	}
}

func TestTheServerClosesConnectionsOfSlowOrIdleClients(t *testing.T) {
	tests := []struct {
		name      string
		opts      func(*webserver.Options)
		exchange  func(t *testing.T, conn net.Conn)
		wantClose time.Duration
	}{
		{
			name: "headers that never finish",
			opts: func(o *webserver.Options) { o.ReadHeaderTimeout = 100 * time.Millisecond },
			exchange: func(t *testing.T, conn net.Conn) {
				_, err := io.WriteString(conn, "GET /livez HTTP/1.1\r\n")
				require.NoError(t, err)
			},
			wantClose: time.Second,
		},
		{
			name: "keep-alive connection left idle",
			opts: func(o *webserver.Options) { o.IdleTimeout = 100 * time.Millisecond },
			exchange: func(t *testing.T, conn net.Conn) {
				_, err := io.WriteString(conn, "GET /livez HTTP/1.1\r\nHost: gofloat\r\n\r\n")
				require.NoError(t, err)
				resp, _ := readResponse(t, conn, time.Second)
				require.Equal(t, http.StatusOK, resp.StatusCode)
			},
			wantClose: time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := testOptions(nil)
			tt.opts(&opts)
			conn := dial(t, start(t, opts))

			tt.exchange(t, conn)

			expectClosed(t, conn, tt.wantClose)
		})
	}
}
