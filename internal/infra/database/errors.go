package database

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The repository's own errors. Services match them with errors.Is and never see a pgx error type.
var (
	ErrNotFound        = errors.New("database: not found")
	ErrUniqueViolation = errors.New("database: unique violation")
	ErrFKViolation     = errors.New("database: foreign key violation")
	ErrLockTimeout     = errors.New("database: lock timeout")
	// ErrVersionMismatch reports an optimistic-lock update that matched no row at the expected version.
	ErrVersionMismatch = errors.New("database: version mismatch")
)

// errorsBySQLState maps the Postgres SQLSTATE codes the repositories react to onto their errors.
var errorsBySQLState = map[string]error{
	"23505": ErrUniqueViolation, // unique_violation
	"23503": ErrFKViolation,     // foreign_key_violation
	"55P03": ErrLockTimeout,     // lock_not_available
}

// TranslateError turns pgx.ErrNoRows and the Postgres errors of errorsBySQLState into the
// repository's errors. The original stays wrapped, so errors.As still finds the *pgconn.PgError and
// its constraint name for the logs. Any other error comes back unchanged, and nil stays nil.
func TranslateError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	translated, known := errorsBySQLState[pgErr.Code]
	if !known {
		return err
	}
	return fmt.Errorf("%w: %w", translated, err)
}

// IsConstraint reports whether err is a Postgres error raised by the constraint or unique index
// called name, for a table with more than one unique key.
func IsConstraint(err error, name string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == name
}
