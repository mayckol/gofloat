package database_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/telemetry"
)

var errDatabaseDown = errors.New("database down")

// fakeKeyRepo serves keys from memory and records every batch written. write, when set, decides
// what a batch write returns. When listHangs is set, the next list blocks until its ctx ends.
type fakeKeyRepo struct {
	mu        sync.Mutex
	keys      []database.LiveKey
	listErr   error
	listHangs bool
	write     func(ctx context.Context) error
	batches   []map[string]time.Time
}

func (r *fakeKeyRepo) ListLiveKeys(ctx context.Context) ([]database.LiveKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listHangs {
		r.listHangs = false
		r.mu.Unlock()
		<-ctx.Done()
		r.mu.Lock()
		return nil, ctx.Err()
	}
	if r.listErr != nil {
		return nil, r.listErr
	}
	return slices.Clone(r.keys), nil
}

func (r *fakeKeyRepo) MarkKeysUsed(ctx context.Context, lastUsed map[string]time.Time) error {
	r.mu.Lock()
	r.batches = append(r.batches, maps.Clone(lastUsed))
	write := r.write
	r.mu.Unlock()
	if write == nil {
		return nil
	}
	return write(ctx)
}

func (r *fakeKeyRepo) setKeys(keys ...database.LiveKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys, r.listErr = keys, nil
}

func (r *fakeKeyRepo) failLists() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listErr = errDatabaseDown
}

func (r *fakeKeyRepo) hangNextList() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listHangs = true
}

func (r *fakeKeyRepo) setWrite(write func(ctx context.Context) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.write = write
}

func (r *fakeKeyRepo) writtenBatches() []map[string]time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.batches)
}

var acmeClientID = uuid.MustParse("0193a5b0-0000-7000-8000-000000000001")

func liveKey(keyID string, expiresAt time.Time) database.LiveKey {
	return database.LiveKey{
		KeyID:      keyID,
		Env:        "live",
		ClientID:   acmeClientID,
		ClientName: "acme",
		Role:       "operator",
		SecretHash: [32]byte{1, 2, 3},
		ExpiresAt:  expiresAt,
	}
}

// runSnapshot runs s until the test ends, and waits for its first load.
func runSnapshot(t *testing.T, s *database.KeySnapshot) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done, "Run at stop")
	})
	synctest.Wait()
}

func found(t *testing.T, s *database.KeySnapshot, keyID string) bool {
	t.Helper()
	_, ok, err := s.Lookup(keyID)
	require.NoError(t, err, "Lookup(%s)", keyID)
	return ok
}

// TC-12: a change in the database shows at the first tick of the interval, not at the max age.
func TestKeySnapshotPicksUpKeyChangesAtTheNextTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		expiresAt := time.Now().Add(30 * 24 * time.Hour)
		repo := &fakeKeyRepo{keys: []database.LiveKey{liveKey("Revoked00001", expiresAt)}}
		s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{Interval: 10 * time.Second, MaxAge: 5 * time.Minute})
		runSnapshot(t, s)
		repo.setKeys(liveKey("New000000001", expiresAt))

		time.Sleep(10*time.Second - time.Nanosecond)
		synctest.Wait()
		assert.True(t, found(t, s, "Revoked00001"), "revoked key 1 ns before the tick")
		assert.False(t, found(t, s, "New000000001"), "new key 1 ns before the tick")

		time.Sleep(time.Nanosecond)
		synctest.Wait()
		assert.False(t, found(t, s, "Revoked00001"), "revoked key right after the tick")
		record, ok, err := s.Lookup("New000000001")
		require.NoError(t, err)
		require.True(t, ok, "new key right after the tick")
		assert.Equal(t, entity.KeyRecord{
			KeyID:      "New000000001",
			Env:        "live",
			ClientID:   acmeClientID,
			ClientName: "acme",
			Role:       entity.RoleOperator,
			SecretHash: [32]byte{1, 2, 3},
			ExpiresAt:  expiresAt,
		}, record)

		time.Sleep(time.Second)
		assert.False(t, found(t, s, "Revoked00001"), "revoked key on retry")
	})
}

// Ticks fall every 10 s and fail from the second load on, so the snapshot loaded at 10 s reaches
// the 5 min max age exactly at the 310 s tick.
func TestKeySnapshotIsUnavailableBeforeTheFirstLoadAndPastTheMaxAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &fakeKeyRepo{listErr: errDatabaseDown}
		s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{Interval: 10 * time.Second, MaxAge: 5 * time.Minute})
		assertUnavailable := func(when string) {
			t.Helper()
			require.ErrorIs(t, s.ReadyCheck(t.Context()), entity.ErrKeysUnavailable, "ReadyCheck %s", when)
			_, ok, err := s.Lookup("Key000000001")
			require.ErrorIs(t, err, entity.ErrKeysUnavailable, "Lookup %s", when)
			assert.False(t, ok, "Lookup %s", when)
		}
		assertAvailable := func(when string) {
			t.Helper()
			require.NoError(t, s.ReadyCheck(t.Context()), "ReadyCheck %s", when)
			assert.True(t, found(t, s, "Key000000001"), "Lookup %s", when)
		}
		runSnapshot(t, s)
		assertUnavailable("after a failed first load")

		repo.setKeys(liveKey("Key000000001", time.Now().Add(time.Hour)))
		time.Sleep(10 * time.Second)
		synctest.Wait()
		assertAvailable("after the first load")

		repo.failLists()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		assertAvailable("at exactly the max age")

		time.Sleep(time.Nanosecond)
		assertUnavailable("at the max age + 1 ns")

		repo.setKeys(liveKey("Key000000001", time.Now().Add(time.Hour)))
		time.Sleep(10*time.Second - time.Nanosecond)
		synctest.Wait()
		assertAvailable("after the next successful reload")
	})
}

// scrape returns the value of every series the Prometheus handler serves, by metric name.
func scrape(t *testing.T, handler http.Handler) map[string]float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	values := map[string]float64{}
	for line := range strings.Lines(rec.Body.String()) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		name, _, _ := strings.Cut(fields[0], "{")
		value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		require.NoError(t, err, line)
		values[name] = value
	}
	return values
}

func authMetrics(t *testing.T, handler http.Handler) map[string]float64 {
	t.Helper()
	all := scrape(t, handler)
	names := []string{"auth_key_refresh_errors_total", "auth_key_snapshot_age_seconds", "auth_keys_expiring"}
	values := map[string]float64{}
	for _, name := range names {
		value, ok := all[name]
		require.True(t, ok, "%s missing from the scrape %v", name, all)
		values[name] = value
	}
	return values
}

// TC-15: the three series under their exact Prometheus names, through the real exporter.
func TestKeySnapshotExportsTheAuthKeyMetrics(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tel, err := telemetry.Setup("api", "", zap.NewNop())
		require.NoError(t, err)
		loadAt := time.Now().Add(2 * time.Second)
		repo := &fakeKeyRepo{keys: []database.LiveKey{
			liveKey("Expiring0001", loadAt.Add(14*24*time.Hour)),
			liveKey("Later0000001", loadAt.Add(14*24*time.Hour+time.Second)),
		}}
		s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
			Interval: 10 * time.Second, MaxAge: 5 * time.Minute, MeterProvider: tel.MeterProvider(), Logger: zap.NewNop(),
		})

		time.Sleep(2 * time.Second)
		assert.Equal(t, map[string]float64{
			"auth_key_refresh_errors_total": 0, "auth_key_snapshot_age_seconds": 2, "auth_keys_expiring": 0,
		}, authMetrics(t, tel.MetricsHandler()), "before the first load")

		runSnapshot(t, s)
		time.Sleep(3 * time.Second)
		assert.Equal(t, map[string]float64{
			"auth_key_refresh_errors_total": 0, "auth_key_snapshot_age_seconds": 3, "auth_keys_expiring": 1,
		}, authMetrics(t, tel.MetricsHandler()), "3 s after the load")

		repo.failLists()
		time.Sleep(7 * time.Second)
		synctest.Wait()
		assert.Equal(t, map[string]float64{
			"auth_key_refresh_errors_total": 1, "auth_key_snapshot_age_seconds": 10, "auth_keys_expiring": 1,
		}, authMetrics(t, tel.MetricsHandler()), "after a failed reload")
	})
}

func TestKeySnapshotLogsOneWarnPerFailedReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core, logs := observer.New(zapcore.WarnLevel)
		repo := &fakeKeyRepo{keys: []database.LiveKey{liveKey("Key000000001", time.Now().Add(time.Hour))}}
		s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
			Interval: 10 * time.Second, MaxAge: 5 * time.Minute, Logger: zap.New(core),
		})
		runSnapshot(t, s)
		assert.Zero(t, logs.Len(), "warn lines after a successful load")

		repo.failLists()
		time.Sleep(20 * time.Second)
		synctest.Wait()

		warnings := logs.FilterMessage("reload api keys failed, kept the last snapshot").All()
		require.Len(t, warnings, 2, "one per failed tick")
		assert.Equal(t, errDatabaseDown.Error(), warnings[0].ContextMap()["error"])
		assert.Equal(t, 2, logs.Len(), "warn lines in all")
	})
}

func TestKeySnapshotWritesUsesInOneBatchPerTickAndKeepsAFailedBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &fakeKeyRepo{write: func(context.Context) error { return errDatabaseDown }}
		s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
			Interval: 10 * time.Second, MaxAge: 5 * time.Minute, Logger: zap.NewNop(),
		})
		runSnapshot(t, s)
		start := time.Now()
		s.MarkUsed("KeyA00000000", start.Add(2*time.Second))
		s.MarkUsed("KeyA00000000", start.Add(time.Second)) // an older request finishing late
		s.MarkUsed("KeyB00000000", start)

		time.Sleep(10 * time.Second)
		synctest.Wait()
		repo.setWrite(nil)
		s.MarkUsed("KeyB00000000", start.Add(3*time.Second))
		time.Sleep(10 * time.Second)
		synctest.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()

		assert.Equal(t, []map[string]time.Time{
			{"KeyA00000000": start.Add(2 * time.Second), "KeyB00000000": start},
			{"KeyA00000000": start.Add(2 * time.Second), "KeyB00000000": start.Add(3 * time.Second)},
		}, repo.writtenBatches(), "a failed batch, its retry, and no write for the empty third tick")
	})
}

// A query stuck on a dead connection never returns on its own. Each one is cut at the interval:
// at the 10 s tick the reload and the write both hang until 20 s. The write runs apart from the
// reloads, so the 20 s tick reloads the keys at once and writes the kept use.
func TestKeySnapshotCutsAHungQueryAtTheIntervalAndRetriesAtTheNextTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core, logs := observer.New(zapcore.WarnLevel)
		expiresAt := time.Now().Add(30 * 24 * time.Hour)
		repo := &fakeKeyRepo{keys: []database.LiveKey{liveKey("Old000000001", expiresAt)}}
		s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{
			Interval: 10 * time.Second, MaxAge: 5 * time.Minute, Logger: zap.New(core),
		})
		runSnapshot(t, s)
		usedAt := time.Now()
		s.MarkUsed("KeyA00000000", usedAt)
		repo.setKeys(liveKey("New000000001", expiresAt))
		repo.hangNextList()
		writeHangs := true
		repo.setWrite(func(ctx context.Context) error {
			if !writeHangs {
				return nil
			}
			writeHangs = false
			<-ctx.Done()
			return ctx.Err()
		})

		time.Sleep(20 * time.Second)
		synctest.Wait()
		assert.True(t, found(t, s, "New000000001"), "new key at the tick after the hung one")
		assert.False(t, found(t, s, "Old000000001"), "old key at the tick after the hung one")

		time.Sleep(20 * time.Second)
		synctest.Wait()
		used := map[string]time.Time{"KeyA00000000": usedAt}
		assert.Equal(t, []map[string]time.Time{used, used}, repo.writtenBatches(), "the hung write and its retry")
		assert.Equal(t, 1, logs.FilterMessage("reload api keys failed, kept the last snapshot").Len(), "reload warn lines")
		assert.Equal(t, 1, logs.FilterMessage("last_used_at write failed, kept for the next one").Len(), "write warn lines")
	})
}

// TC-36: the final write runs inside the closers' 2 s deadline and never eats more than 1 s of it.
func TestKeySnapshotFlushLastUsedTakesAtMostOneSecondAndReturnsNil(t *testing.T) {
	tests := []struct {
		name        string
		pendingKeys []string
		write       func(ctx context.Context) error
		wantTook    time.Duration
		wantWrites  int
		wantLost    []int64
	}{
		{
			name:        "a write that hangs is cut at 1 s",
			pendingKeys: []string{"KeyA00000000", "KeyB00000000", "KeyC00000000"},
			write: func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			},
			wantTook:   time.Second,
			wantWrites: 1,
			wantLost:   []int64{3},
		},
		{
			name:        "a write that fails at once",
			pendingKeys: []string{"KeyA00000000"},
			write:       func(context.Context) error { return errDatabaseDown },
			wantWrites:  1,
			wantLost:    []int64{1},
		},
		{
			name:  "nothing pending",
			write: func(context.Context) error { return errDatabaseDown },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				core, logs := observer.New(zapcore.InfoLevel)
				repo := &fakeKeyRepo{write: tt.write}
				s := database.NewKeySnapshot(repo, database.KeySnapshotOptions{Logger: zap.New(core)})
				for _, keyID := range tt.pendingKeys {
					s.MarkUsed(keyID, time.Now())
				}
				closers, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()

				start := time.Now()
				err := s.FlushLastUsed(closers)

				require.NoError(t, err, "a lost write must not fail the stop")
				assert.Equal(t, tt.wantTook, time.Since(start), "time taken")
				deadline, _ := closers.Deadline()
				assert.GreaterOrEqual(t, time.Until(deadline), time.Second, "time left for the closers after it")
				assert.Len(t, repo.writtenBatches(), tt.wantWrites, "writes")
				var lost []int64
				for _, entry := range logs.All() {
					assert.Equal(t, zapcore.WarnLevel, entry.Level, entry.Message)
					assert.Equal(t, "final last_used_at write failed", entry.Message)
					lost = append(lost, entry.ContextMap()["lost"].(int64))
				}
				assert.Equal(t, tt.wantLost, lost, "lost count of each log line")
			})
		})
	}
}
