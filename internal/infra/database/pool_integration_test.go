//go:build integration

package database_test

import (
	"crypto/rand"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/testdb"
)

func TestPingCheckPassesAgainstAHealthyDatabase(t *testing.T) {
	_, databaseURL := testdb.New(t)
	opts := database.PoolOptions{
		URL:             databaseURL,
		MaxConns:        3,
		ConnectTimeout:  4 * time.Second,
		MaxConnLifetime: 7 * time.Minute,
		MaxConnIdleTime: 2 * time.Minute,
	}

	pool, err := database.NewPool(opts)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	require.NoError(t, database.PingCheck(pool)(t.Context()))
	config := pool.Config()
	assert.Equal(t, opts.MaxConns, config.MaxConns, "MaxConns")
	assert.Equal(t, opts.ConnectTimeout, config.ConnConfig.ConnectTimeout, "ConnectTimeout")
	assert.Equal(t, opts.MaxConnLifetime, config.MaxConnLifetime, "MaxConnLifetime")
	assert.Equal(t, opts.MaxConnIdleTime, config.MaxConnIdleTime, "MaxConnIdleTime")
}

// The pool must not connect when it is built, so the api starts while Postgres is down; the ping
// error is logged by /readyz, so it must not hold the password.
func TestPingCheckFailsWithoutThePasswordWhenNothingListens(t *testing.T) {
	password := "pw-" + rand.Text()
	databaseURL := "postgres://gofloat:" + password + "@" + closedLoopbackAddress(t) + "/gofloat?sslmode=disable"

	pool, err := database.NewPool(database.PoolOptions{URL: databaseURL, MaxConns: 2, ConnectTimeout: 2 * time.Second})
	require.NoError(t, err, "NewPool connected eagerly")
	t.Cleanup(pool.Close)

	err = database.PingCheck(pool)(t.Context())
	require.Error(t, err, "ping against a closed port")
	assert.NotContains(t, err.Error(), password)
}

func TestNewPoolRejectsAnInvalidURLWithoutThePassword(t *testing.T) {
	password := "pw-" + rand.Text()

	_, err := database.NewPool(database.PoolOptions{URL: "postgres://gofloat:" + password + "@h:notaport/gofloat", MaxConns: 2})

	require.Error(t, err)
	assert.NotContains(t, err.Error(), password)
}

// A query run under a request's span shows in its trace, but its argument values, possibly
// secrets, never reach an exported span.
func TestPoolRecordsQueriesAsChildSpansWithoutTheirArguments(t *testing.T) {
	_, databaseURL := testdb.New(t)
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	pool, err := database.NewPool(database.PoolOptions{URL: databaseURL, MaxConns: 2, ConnectTimeout: 4 * time.Second, TracerProvider: provider})
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	secret := "pw-" + rand.Text()

	ctx, parent := provider.Tracer("test").Start(t.Context(), "request")
	var echoed string
	require.NoError(t, pool.QueryRow(ctx, "SELECT $1::text", secret).Scan(&echoed))
	parent.End()
	require.Equal(t, secret, echoed)

	// The query span is the request span's child; the prepare span under it carries the statement too.
	var queries []sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		isRequestChild := span.Parent().SpanID() == parent.SpanContext().SpanID()
		if isRequestChild && attributeValue(span, "db.query.text") == "SELECT $1::text" {
			queries = append(queries, span)
		}
		for _, kv := range span.Attributes() {
			assert.NotContains(t, kv.Value.String(), secret, "span %q attribute %s holds the query argument", span.Name(), kv.Key)
		}
	}
	require.Len(t, queries, 1, "child spans of the request with statement SELECT $1::text")
	assert.Equal(t, parent.SpanContext().TraceID(), queries[0].SpanContext().TraceID(), "trace of the query span")
}

func attributeValue(span sdktrace.ReadOnlySpan, key attribute.Key) string {
	for _, kv := range span.Attributes() {
		if kv.Key == key {
			return kv.Value.String()
		}
	}
	return ""
}

// closedLoopbackAddress returns a loopback address where nothing listens: a port the kernel just
// handed out and that the test released.
func closedLoopbackAddress(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	return address
}
