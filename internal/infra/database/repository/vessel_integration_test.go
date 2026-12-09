//go:build integration

package repository_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/testdb"
)

// The position log is add-only (A4): even direct SQL can neither change nor remove a row.
func TestVesselPositionsRefuseUpdateDeleteAndTruncate(t *testing.T) {
	pool, _ := testdb.New(t)
	access := repository.NewAPIAccessRepository(pool)
	client, err := access.CreateClient(t.Context(), uuid.Must(uuid.NewV7()), "fleet", string(entity.RoleFleetAdmin))
	require.NoError(t, err)
	repo := repository.NewVesselRepository(pool)
	now := time.Now().UTC()
	location := entity.NewLocation(1, 2, nil, nil)
	vessel := entity.Vessel{ID: uuid.Must(uuid.NewV7()), Name: "Aurora", CapacityTonnes: 10, Location: &location,
		CreatedAt: now, CreatedBy: client.ID}
	require.NoError(t, repo.Insert(t.Context(), vessel))
	position := entity.VesselPosition{ID: uuid.Must(uuid.NewV7()), VesselID: vessel.ID, Location: location,
		RecordedAt: now, CreatedBy: client.ID}
	require.NoError(t, repo.InsertPosition(t.Context(), position))

	for _, statement := range []string{
		`UPDATE vessel_positions SET latitude = 3`,
		`DELETE FROM vessel_positions`,
		`TRUNCATE vessel_positions`,
	} {
		_, err := pool.Exec(t.Context(), statement)
		assert.Error(t, err, statement)
	}

	stored, err := repo.LatestPosition(t.Context(), vessel.ID)
	require.NoError(t, err)
	assert.Equal(t, position.ID, stored.ID)
	assert.Equal(t, 1.0, *stored.Location.Latitude)
}
