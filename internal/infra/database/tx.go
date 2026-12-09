package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier runs queries on the pool or in a transaction. Both *pgxpool.Pool and pgx.Tx implement
// it, and so does the DBTX of the sqlc-generated code.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type txKey struct{}

// QuerierFrom returns the transaction ctx carries, inside a WithTx, and the pool otherwise.
// Repositories take their querier from here on every call.
func QuerierFrom(ctx context.Context, pool *pgxpool.Pool) Querier {
	if tx, inTx := ctx.Value(txKey{}).(pgx.Tx); inTx {
		return tx
	}
	return pool
}

// PostgresTxManager is the TxManager of the Postgres pool.
type PostgresTxManager struct {
	pool *pgxpool.Pool
}

// NewTxManager returns a TxManager that opens its transactions on pool.
func NewTxManager(pool *pgxpool.Pool) *PostgresTxManager {
	return &PostgresTxManager{pool: pool}
}

// WithTx implements TxManager. A commit error, such as a deferred constraint, comes back translated.
// A callback must return any error from a nested write so the outer transaction rolls back its changes.
func (m *PostgresTxManager) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, inTx := ctx.Value(txKey{}).(pgx.Tx); inTx {
		return fn(ctx)
	}
	tx, err := m.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("database: begin: %w", err)
	}
	// Runs on every way out. After a commit it does nothing; after an error, a panic (which goes
	// on to the caller) or runtime.Goexit it rolls back and gives the connection back to the pool.
	// WithoutCancel lets it run when ctx is the reason fn failed.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := fn(context.WithValue(ctx, txKey{}, tx)); err != nil {
		return err
	}
	return TranslateError(tx.Commit(ctx))
}
