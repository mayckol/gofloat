//go:build integration

package database_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/testdb"
)

var errRejected = errors.New("rejected by fn")

func TestWithTxCommitsWhenFnReturnsNil(t *testing.T) {
	pool := newFixture(t)

	err := database.NewTxManager(pool).WithTx(t.Context(), func(ctx context.Context) error {
		return insertParent(ctx, pool, 1)
	})

	require.NoError(t, err)
	assert.Equal(t, 1, countRows(t, pool, "parents"), "rows stored after the commit")
}

func TestWithTxRollsBackAndReturnsTheErrorOfFn(t *testing.T) {
	pool := newFixture(t)

	err := database.NewTxManager(pool).WithTx(t.Context(), func(ctx context.Context) error {
		require.NoError(t, insertParent(ctx, pool, 1))
		return errRejected
	})

	require.ErrorIs(t, err, errRejected)
	assert.Equal(t, 0, countRows(t, pool, "parents"), "rows stored after the rollback")
}

func TestWithTxInsideFnJoinsTheOuterTransaction(t *testing.T) {
	pool := newFixture(t)
	txManager := database.NewTxManager(pool)

	err := txManager.WithTx(t.Context(), func(ctx context.Context) error {
		require.NoError(t, insertParent(ctx, pool, 1))
		innerErr := txManager.WithTx(ctx, func(ctx context.Context) error {
			return insertParent(ctx, pool, 2)
		})
		require.NoError(t, innerErr, "inner WithTx")
		return errRejected
	})

	require.ErrorIs(t, err, errRejected)
	assert.Equal(t, 0, countRows(t, pool, "parents"), "rows stored after the outer rollback")
}

func TestWithTxRollsBackOnPanicAndPanicsAgain(t *testing.T) {
	pool := newFixture(t)
	panicValue := errors.New("boom")

	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		_ = database.NewTxManager(pool).WithTx(t.Context(), func(ctx context.Context) error {
			require.NoError(t, insertParent(ctx, pool, 1))
			panic(panicValue)
		})
		return nil
	}()

	assert.Equal(t, panicValue, recovered, "panic value seen by the caller")
	assert.Equal(t, int32(0), pool.Stat().AcquiredConns(), "connections still out of the pool")
	assert.Equal(t, 0, countRows(t, pool, "parents"), "rows stored after the panic")
}

func TestWithTxReturnsADeferredConstraintFailureAtCommitTranslated(t *testing.T) {
	pool := newFixture(t)

	err := database.NewTxManager(pool).WithTx(t.Context(), func(ctx context.Context) error {
		_, err := database.QuerierFrom(ctx, pool).Exec(ctx,
			"INSERT INTO deferred_children (id, parent_id) VALUES (1, 999)")
		return err
	})

	require.ErrorIs(t, err, database.ErrFKViolation)
	assert.Equal(t, 0, countRows(t, pool, "deferred_children"), "rows stored after the failed commit")
}

// newFixture returns a pool on a fresh migrated schema with the tables these tests write to.
func newFixture(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testdb.New(t)
	_, err := pool.Exec(t.Context(), `
		CREATE TABLE parents (
			id int PRIMARY KEY CONSTRAINT parents_id_positive CHECK (id > 0),
			code text CONSTRAINT parents_code_key UNIQUE
		);
		CREATE TABLE children (
			id int PRIMARY KEY,
			parent_id int CONSTRAINT children_parent_fk REFERENCES parents (id)
		);
		CREATE TABLE deferred_children (
			id int PRIMARY KEY,
			parent_id int CONSTRAINT deferred_children_parent_fk REFERENCES parents (id)
				DEFERRABLE INITIALLY DEFERRED
		)`)
	require.NoError(t, err)
	return pool
}

// insertParent writes through the querier helper, as a repository does.
func insertParent(ctx context.Context, pool *pgxpool.Pool, id int) error {
	_, err := database.QuerierFrom(ctx, pool).Exec(ctx, "INSERT INTO parents (id) VALUES ($1)", id)
	return err
}

// countRows reads on the pool, outside any transaction of the test.
func countRows(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var count int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&count))
	return count
}
