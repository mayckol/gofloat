package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
)

// PoolOptions are the connection settings of the pool, read from env by the caller.
type PoolOptions struct {
	// URL is a postgres:// URL. It holds the password, so it is never logged or put in an error.
	URL             string
	MaxConns        int32
	ConnectTimeout  time.Duration
	MaxConnLifetime time.Duration
	MaxConnIdleTime time.Duration
	// TracerProvider records a span per query, child of the span in the query's context. Nil uses
	// the global provider.
	TracerProvider trace.TracerProvider
}

// NewPool builds a pool that opens its first connection on first use, so the process starts while
// Postgres is down. Its errors never hold the URL or its password.
func NewPool(opts PoolOptions) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(opts.URL)
	if err != nil {
		// pgx's parse error quotes the URL, and redacts the password only on a best-effort basis.
		return nil, errors.New("pool: the database URL is not a valid postgres:// URL")
	}
	config.MaxConns = opts.MaxConns
	config.ConnConfig.ConnectTimeout = opts.ConnectTimeout
	config.MaxConnLifetime = opts.MaxConnLifetime
	config.MaxConnIdleTime = opts.MaxConnIdleTime
	// Query parameters stay out of the spans: argument values may be secrets.
	config.ConnConfig.Tracer = otelpgx.NewTracer(otelpgx.WithTracerProvider(opts.TracerProvider))
	// With MinConns at 0, the pool connects on the first Acquire, never here.
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("pool: %w", err)
	}
	return pool, nil
}

// PingCheck returns a readiness check that pings Postgres through pool. Its error comes from pgx's
// connect or query error, which names the host, user and database but never the password.
func PingCheck(pool *pgxpool.Pool) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if err := pool.Ping(ctx); err != nil {
			return fmt.Errorf("ping: %w", err)
		}
		return nil
	}
}
