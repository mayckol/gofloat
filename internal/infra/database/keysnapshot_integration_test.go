//go:build integration

package database_test

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/internal/infra/webserver/webservertest"
	"github.com/mayckol/gofloat/internal/testdb"
)

// startKeySnapshot runs s until the test ends and waits for its first load.
func startKeySnapshot(t *testing.T, s *database.KeySnapshot) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done, "Run at stop")
	})
	require.Eventually(t, func() bool { return s.ReadyCheck(ctx) == nil }, 5*time.Second, 10*time.Millisecond,
		"the first load never succeeded")
}

func inSnapshot(s *database.KeySnapshot, keyID string) bool {
	_, ok, err := s.Lookup(keyID)
	return err == nil && ok
}

func TestKeySnapshotLoadsOnlyLiveKeysAndDropsAKeyRevokedAfterTheLoad(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	acme := createAPIAccessClient(t, repo, "acme", "operator")
	gone := createAPIAccessClient(t, repo, "gone", "admin")
	now := time.Now()
	live := createAPIAccessKey(t, repo, acme.ID, "Live00000001", now.Add(-time.Hour), 24*time.Hour)
	createAPIAccessKey(t, repo, acme.ID, "Revoked00001", now.Add(-time.Hour), 24*time.Hour)
	createAPIAccessKey(t, repo, acme.ID, "Expired00001", now.Add(-2*time.Hour), time.Hour)
	createAPIAccessKey(t, repo, gone.ID, "Disabled0001", now.Add(-time.Hour), 24*time.Hour)
	_, _, err := repo.RevokeKey(t.Context(), "Revoked00001", "alice")
	require.NoError(t, err)
	_, _, err = repo.DisableClient(t.Context(), "gone", "alice")
	require.NoError(t, err)
	s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
		Interval: 100 * time.Millisecond, MaxAge: time.Minute, Logger: zap.NewNop(),
	})

	startKeySnapshot(t, s)

	record, ok, err := s.Lookup("Live00000001")
	require.NoError(t, err)
	require.True(t, ok, "live key missing from the snapshot")
	assert.Equal(t, entity.KeyRecord{
		KeyID:      "Live00000001",
		Env:        "live",
		ClientID:   acme.ID,
		ClientName: "acme",
		Role:       entity.RoleOperator,
		SecretHash: live.SecretHash,
		ExpiresAt:  live.ExpiresAt,
	}, record)
	for _, keyID := range []string{"Revoked00001", "Expired00001", "Disabled0001"} {
		assert.False(t, inSnapshot(s, keyID), "%s is in the snapshot", keyID)
	}

	_, _, err = repo.RevokeKey(t.Context(), "Live00000001", "alice")
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return !inSnapshot(s, "Live00000001") }, 5*time.Second, 10*time.Millisecond,
		"a key revoked after the load stayed in the snapshot")
}

func TestKeySnapshotWritesLastUsedAtAndLeavesUpdatedAtAlone(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	client := createAPIAccessClient(t, repo, "acme", "viewer")
	createAPIAccessKey(t, repo, client.ID, "KeyA00000000", time.Now().Add(-time.Hour), 24*time.Hour)
	createAPIAccessKey(t, repo, client.ID, "KeyB00000000", time.Now().Add(-time.Hour), 24*time.Hour)
	s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
		Interval: 100 * time.Millisecond, MaxAge: time.Minute, Logger: zap.NewNop(),
	})
	startKeySnapshot(t, s)
	used := time.Now().UTC().Truncate(time.Microsecond)

	s.MarkUsed("KeyA00000000", used)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		key, err := repo.KeyByID(t.Context(), "KeyA00000000")
		require.NoError(c, err)
		assert.Equal(c, &used, key.LastUsedAt, "last_used_at of KeyA00000000")
		assert.Equal(c, key.CreatedAt, key.UpdatedAt, "updated_at of KeyA00000000 changed")
	}, 5*time.Second, 10*time.Millisecond)
	unused, err := repo.KeyByID(t.Context(), "KeyB00000000")
	require.NoError(t, err)
	assert.Nil(t, unused.LastUsedAt, "last_used_at of the unused key")
}

func TestKeySnapshotKeepsTheLastKeysAndCountsTheErrorWhenAReloadFails(t *testing.T) {
	pool, _ := testdb.New(t)
	repo := repository.NewAPIAccessRepository(pool)
	client := createAPIAccessClient(t, repo, "acme", "viewer")
	createAPIAccessKey(t, repo, client.ID, "Live00000001", time.Now().Add(-time.Hour), 24*time.Hour)
	provider, reader := webservertest.NewMeterProvider()
	core, logs := observer.New(zapcore.WarnLevel)
	s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
		Interval: 100 * time.Millisecond, MaxAge: time.Minute, MeterProvider: provider, Logger: zap.New(core),
	})
	startKeySnapshot(t, s)
	require.Equal(t, int64(0), refreshErrors(t, reader), "errors after a successful load")

	pool.Close()

	require.Eventually(t, func() bool { return logs.Len() > 0 }, 5*time.Second, 10*time.Millisecond,
		"no warn line after the pool closed")
	assert.Positive(t, refreshErrors(t, reader), "auth.key.refresh.errors after a failed reload")
	assert.Equal(t, "reload api keys failed, kept the last snapshot", logs.All()[0].Message)
	require.NoError(t, s.ReadyCheck(t.Context()), "readiness inside the max age")
	assert.True(t, inSnapshot(s, "Live00000001"), "the last snapshot was dropped")
}

func refreshErrors(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name == "auth.key.refresh.errors" && ok && len(sum.DataPoints) == 1 {
				return sum.DataPoints[0].Value
			}
		}
	}
	require.Fail(t, "auth.key.refresh.errors not collected")
	return 0
}

// createAPIAccessClient and createAPIAccessKey store a client and a key for the snapshot to load.
func createAPIAccessClient(t *testing.T, repo *repository.APIAccessRepository, name, role string) database.APIClient {
	t.Helper()
	client, err := repo.CreateClient(t.Context(), uuid.Must(uuid.NewV7()), name, role)
	require.NoError(t, err)
	return client
}

func createAPIAccessKey(t *testing.T, repo *repository.APIAccessRepository, clientID uuid.UUID, keyID string,
	createdAt time.Time, ttl time.Duration,
) database.APIKey {
	t.Helper()
	key, err := repo.CreateKey(t.Context(), database.NewAPIKey{
		KeyID:      keyID,
		Env:        "live",
		ClientID:   clientID,
		SecretHash: sha256.Sum256([]byte(keyID)),
		CreatedAt:  createdAt,
		ExpiresAt:  createdAt.Add(ttl),
	})
	require.NoError(t, err)
	return key
}
