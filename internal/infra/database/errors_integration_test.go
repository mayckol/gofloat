//go:build integration

package database_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database"
)

var repositoryErrors = []error{
	database.ErrNotFound,
	database.ErrUniqueViolation,
	database.ErrFKViolation,
	database.ErrLockTimeout,
	database.ErrVersionMismatch,
}

func TestTranslateErrorMapsRealPostgresErrors(t *testing.T) {
	tests := []struct {
		name string
		// cause makes Postgres fail, as a repository call would, and returns the error it got.
		cause          func(t *testing.T, pool *pgxpool.Pool) error
		want           error
		wantCode       string
		wantConstraint string
	}{
		{
			name: "unique violation",
			cause: func(t *testing.T, pool *pgxpool.Pool) error {
				exec(t, pool, "INSERT INTO parents (id, code) VALUES (1, 'a')")
				_, err := pool.Exec(t.Context(), "INSERT INTO parents (id, code) VALUES (2, 'a')")
				return err
			},
			want: database.ErrUniqueViolation, wantCode: "23505", wantConstraint: "parents_code_key",
		},
		{
			name: "foreign key violation, wrapped by the repository",
			cause: func(t *testing.T, pool *pgxpool.Pool) error {
				_, err := pool.Exec(t.Context(), "INSERT INTO children (id, parent_id) VALUES (1, 999)")
				return fmt.Errorf("insert child: %w", err)
			},
			want: database.ErrFKViolation, wantCode: "23503", wantConstraint: "children_parent_fk",
		},
		{
			name:  "lock timeout on a row another connection holds",
			cause: lockTimeout,
			want:  database.ErrLockTimeout, wantCode: "55P03",
		},
		{
			name: "no row, wrapped by the repository",
			cause: func(t *testing.T, pool *pgxpool.Pool) error {
				var id int
				err := pool.QueryRow(t.Context(), "SELECT id FROM parents WHERE id = 1").Scan(&id)
				return fmt.Errorf("select parent: %w", err)
			},
			want: database.ErrNotFound,
		},
		{
			name: "check violation passes through",
			cause: func(t *testing.T, pool *pgxpool.Pool) error {
				_, err := pool.Exec(t.Context(), "INSERT INTO parents (id) VALUES (-1)")
				return err
			},
			wantCode: "23514", wantConstraint: "parents_id_positive",
		},
		{
			name: "no error stays nil",
			cause: func(t *testing.T, pool *pgxpool.Pool) error {
				_, err := pool.Exec(t.Context(), "INSERT INTO parents (id) VALUES (1)")
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := tt.cause(t, newFixture(t))

			got := database.TranslateError(original)

			for _, repositoryErr := range repositoryErrors {
				assert.Equal(t, errors.Is(tt.want, repositoryErr), errors.Is(got, repositoryErr),
					"errors.Is(%v, %v)", got, repositoryErr)
			}
			if tt.want == nil {
				assert.Equal(t, original, got, "an untranslated error comes back unchanged")
			}
			assert.ErrorIs(t, got, original, "the original is no longer wrapped")
			assertPgError(t, got, tt.wantCode, tt.wantConstraint)
		})
	}
}

func assertPgError(t *testing.T, err error, wantCode, wantConstraint string) {
	t.Helper()
	if wantCode == "" {
		return
	}
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "the *pgconn.PgError is lost")
	assert.Equal(t, wantCode, pgErr.Code, "SQLSTATE")
	assert.Equal(t, wantConstraint, pgErr.ConstraintName, "constraint name")
}

// lockTimeout holds a row lock in one transaction and updates the same row from a second
// connection whose lock_timeout is 100 ms.
func lockTimeout(t *testing.T, pool *pgxpool.Pool) error {
	exec(t, pool, "INSERT INTO parents (id) VALUES (1)")
	holder, err := pool.Begin(t.Context())
	require.NoError(t, err)
	// t.Context() is cancelled before cleanups run.
	t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) })
	_, err = holder.Exec(t.Context(), "SELECT id FROM parents WHERE id = 1 FOR UPDATE")
	require.NoError(t, err)

	waiter, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = waiter.Rollback(t.Context()) }()
	_, err = waiter.Exec(t.Context(), "SET LOCAL lock_timeout = '100ms'")
	require.NoError(t, err)
	_, err = waiter.Exec(t.Context(), "UPDATE parents SET code = 'b' WHERE id = 1")
	return err
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	_, err := pool.Exec(t.Context(), sql)
	require.NoError(t, err)
}
