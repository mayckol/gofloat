//go:build integration

package testdb

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// ApplyDemoSeed runs the repository's demo SQL files in name order, as Compose does.
func ApplyDemoSeed(t *testing.T, pool *pgxpool.Pool) error {
	t.Helper()
	_, source, _, ok := runtime.Caller(0)
	require.True(t, ok, "locating the demo seed directory")
	files, err := filepath.Glob(filepath.Join(filepath.Dir(source), "../infra/database/seed/*.sql"))
	require.NoError(t, err)
	require.NotEmpty(t, files, "no demo seed files found")
	for _, file := range files {
		sql, err := os.ReadFile(file)
		require.NoError(t, err)
		if _, err := pool.Exec(t.Context(), string(sql)); err != nil {
			return fmt.Errorf("applying %s: %w", filepath.Base(file), err)
		}
	}
	return nil
}
