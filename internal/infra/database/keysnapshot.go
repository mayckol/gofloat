package database

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/logger"
)

// KeySnapshotRepository is where a KeySnapshot reads the live keys and writes their last use.
// APIAccessRepository implements it.
type KeySnapshotRepository interface {
	ListLiveKeys(ctx context.Context) ([]LiveKey, error)
	MarkKeysUsed(ctx context.Context, lastUsed map[string]time.Time) error
}

// KeySnapshotOptions configure a KeySnapshot.
type KeySnapshotOptions struct {
	// Interval is the time between two reloads, and between two writes of last_used_at.
	Interval time.Duration
	// MaxAge is the oldest a snapshot may be and still be used. At exactly MaxAge it is still used.
	MaxAge time.Duration
	// Now is the clock the age is measured with. Nil uses time.Now.
	Now func() time.Time
	// MeterProvider gets the three auth key instruments. Nil records nothing.
	MeterProvider metric.MeterProvider
	// Logger gets the warn lines of failed reloads and writes. Nil uses the base logger.
	Logger *zap.Logger
}

// keySet is one loaded list of keys. It is never changed once stored.
type keySet struct {
	keys     map[string]entity.KeyRecord
	loadedAt time.Time
	expiring int64
}

// KeySnapshot holds the live keys in memory, so authenticating a request never queries the
// database. Run reloads them every interval; a failed reload keeps the last list. The uses MarkUsed
// records are written to last_used_at in one batch per interval, and once more by FlushLastUsed.
type KeySnapshot struct {
	repo      KeySnapshotRepository
	interval  time.Duration
	maxAge    time.Duration
	now       func() time.Time
	log       *zap.Logger
	startedAt time.Time

	current       atomic.Pointer[keySet]
	refreshErrors metric.Int64Counter

	mu       sync.Mutex
	lastUsed map[string]time.Time
}

var _ entity.KeyStore = (*KeySnapshot)(nil)

// NewKeySnapshot returns a snapshot that holds no keys until Run loads them. Its age counts from now.
func NewKeySnapshot(repo KeySnapshotRepository, opts KeySnapshotOptions) *KeySnapshot {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MeterProvider == nil {
		opts.MeterProvider = noop.NewMeterProvider()
	}
	if opts.Logger == nil {
		opts.Logger = logger.FromContext(context.Background())
	}
	s := &KeySnapshot{
		repo:      repo,
		interval:  opts.Interval,
		maxAge:    opts.MaxAge,
		now:       opts.Now,
		log:       opts.Logger,
		startedAt: opts.Now(),
		lastUsed:  map[string]time.Time{},
	}
	s.createInstruments(opts.MeterProvider)
	return s
}

// createInstruments creates auth.key.refresh.errors, exported at 0 from the start, and the two
// gauges read at scrape time: auth.key.snapshot.age and auth.keys.expiring.
func (s *KeySnapshot) createInstruments(provider metric.MeterProvider) {
	meter := provider.Meter("github.com/mayckol/gofloat/internal/infra/database")
	// The names are fixed and valid, so creating the instruments never fails.
	s.refreshErrors, _ = meter.Int64Counter(
		"auth.key.refresh.errors",
		metric.WithDescription("Key reloads that failed and kept the last snapshot."),
	)
	s.refreshErrors.Add(context.Background(), 0)
	_, _ = meter.Float64ObservableGauge(
		"auth.key.snapshot.age",
		metric.WithUnit("s"),
		metric.WithDescription("Age of the key snapshot; before the first load, time since the loader started."),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
			o.Observe(s.age().Seconds())
			return nil
		}),
	)
	_, _ = meter.Int64ObservableGauge(
		"auth.keys.expiring",
		metric.WithDescription("Keys of the snapshot that expire at most 14 days after it was loaded."),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(s.expiring())
			return nil
		}),
	)
}

// Run loads the keys at once, then every interval. The pending uses are written every interval on
// their own goroutine, so a write stuck until its limit never delays a reload. Run returns nil once
// ctx ends and both have stopped; a reload or write cut short by that end is not logged.
func (s *KeySnapshot) Run(ctx context.Context) error {
	s.reload(ctx)
	var writes sync.WaitGroup
	writes.Go(func() { s.every(ctx, s.writeTick) })
	s.every(ctx, s.reload)
	writes.Wait()
	return nil
}

// every runs step at each interval until ctx ends.
func (s *KeySnapshot) every(ctx context.Context, step func(context.Context)) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			step(ctx)
		}
	}
}

// Lookup returns the record of keyID from the snapshot. It fails with entity.ErrKeysUnavailable
// before the first load and once the snapshot is older than the max age.
func (s *KeySnapshot) Lookup(keyID string) (entity.KeyRecord, bool, error) {
	set, err := s.fresh()
	if err != nil {
		return entity.KeyRecord{}, false, err
	}
	record, found := set.keys[keyID]
	return record, found, nil
}

// MarkUsed records that keyID authenticated a request at the given time. Only the latest use of
// each key is kept until the next write.
func (s *KeySnapshot) MarkUsed(keyID string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordUse(keyID, at)
}

// ReadyCheck is the auth_keys readiness check. It fails exactly when Lookup does.
func (s *KeySnapshot) ReadyCheck(context.Context) error {
	_, err := s.fresh()
	return err
}

// FlushLastUsed writes the pending uses at stop; it is registered as a closer. The write gets at
// most 1 s of the closers' shared deadline, so the closers after it keep the rest. A failed write
// logs one warn line with how many uses were lost and returns nil, so the stop still exits 0.
// With nothing pending it sends no query.
func (s *KeySnapshot) FlushLastUsed(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if lost, err := s.writeLastUsed(ctx); err != nil {
		s.log.Warn("final last_used_at write failed", zap.Int("lost", lost), zap.Error(err))
	}
	return nil
}

// reload gets at most one interval, so a query stuck on a dead connection fails and the next tick
// tries again on a fresh one. Between two good reloads the snapshot thus ages up to two intervals.
func (s *KeySnapshot) reload(ctx context.Context) {
	queryCtx, cancel := context.WithTimeout(ctx, s.interval)
	defer cancel()
	rows, err := s.repo.ListLiveKeys(queryCtx)
	if err != nil {
		s.reloadFailed(ctx, err)
		return
	}
	s.current.Store(newKeySet(rows, s.now()))
}

func (s *KeySnapshot) reloadFailed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	s.refreshErrors.Add(ctx, 1)
	s.log.Warn("reload api keys failed, kept the last snapshot", zap.Error(err))
}

func newKeySet(rows []LiveKey, loadedAt time.Time) *keySet {
	set := &keySet{keys: make(map[string]entity.KeyRecord, len(rows)), loadedAt: loadedAt}
	expiringBy := loadedAt.Add(14 * 24 * time.Hour)
	for _, row := range rows {
		set.keys[row.KeyID] = entity.KeyRecord{
			KeyID:      row.KeyID,
			Env:        row.Env,
			ClientID:   row.ClientID,
			ClientName: row.ClientName,
			Role:       entity.Role(row.Role),
			SecretHash: row.SecretHash,
			ExpiresAt:  row.ExpiresAt,
		}
		if !row.ExpiresAt.After(expiringBy) {
			set.expiring++
		}
	}
	return set
}

func (s *KeySnapshot) fresh() (*keySet, error) {
	set := s.current.Load()
	if set == nil || s.now().Sub(set.loadedAt) > s.maxAge {
		return nil, entity.ErrKeysUnavailable
	}
	return set, nil
}

func (s *KeySnapshot) age() time.Duration {
	since := s.startedAt
	if set := s.current.Load(); set != nil {
		since = set.loadedAt
	}
	return s.now().Sub(since)
}

func (s *KeySnapshot) expiring() int64 {
	if set := s.current.Load(); set != nil {
		return set.expiring
	}
	return 0
}

// writeTick gets at most one interval, like reload.
func (s *KeySnapshot) writeTick(ctx context.Context) {
	writeCtx, cancel := context.WithTimeout(ctx, s.interval)
	defer cancel()
	kept, err := s.writeLastUsed(writeCtx)
	if err != nil && ctx.Err() == nil {
		s.log.Warn("last_used_at write failed, kept for the next one", zap.Int("kept", kept), zap.Error(err))
	}
}

// writeLastUsed sends the pending uses in one batch and returns how many it sent. A failed batch
// goes back to the pending uses, under any later use of the same key.
func (s *KeySnapshot) writeLastUsed(ctx context.Context) (int, error) {
	batch := s.takeLastUsed()
	if len(batch) == 0 {
		return 0, nil
	}
	err := s.repo.MarkKeysUsed(ctx, batch)
	if err != nil {
		s.restoreLastUsed(batch)
	}
	return len(batch), err
}

func (s *KeySnapshot) takeLastUsed() map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	batch := s.lastUsed
	s.lastUsed = map[string]time.Time{}
	return batch
}

func (s *KeySnapshot) restoreLastUsed(batch map[string]time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for keyID, at := range batch {
		s.recordUse(keyID, at)
	}
}

// recordUse keeps the later of at and the use already pending for keyID. The caller holds s.mu.
func (s *KeySnapshot) recordUse(keyID string, at time.Time) {
	if at.After(s.lastUsed[keyID]) {
		s.lastUsed[keyID] = at
	}
}
