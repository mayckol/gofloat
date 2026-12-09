//go:build integration

package repository_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/testdb"
)

// Two writers that read the same version race at the database: the guard in the UPDATE lets only the
// first one through, even when neither saw the other's change.
func TestUpdateWritesOnlyAtTheVersionItRead(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewFacilityRepository(pool)
	read, err := repo.Get(t.Context(), "NLRTM")
	require.NoError(t, err)

	first := read
	first.Name = "Rotterdam Europoort"
	updated, err := repo.Update(t.Context(), first)
	require.NoError(t, err)
	assert.Equal(t, read.Version+1, updated.Version)

	second := read
	second.Name = "Rotterdam Maasvlakte"
	_, err = repo.Update(t.Context(), second)
	require.ErrorIs(t, err, database.ErrVersionMismatch)

	stored, err := repo.Get(t.Context(), "NLRTM")
	require.NoError(t, err)
	assert.Equal(t, "Rotterdam Europoort", stored.Name)
}
