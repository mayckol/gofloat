package service

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/logger"
)

// outboxCleanupBatch is how many outbox rows one delete statement removes, so no statement holds many locks.
const outboxCleanupBatch = 500

// Maintenance removes technical data once its job is done (Q26). Expired idempotency keys already count
// as absent, so deleting them only gives the space back. An outbox row goes only once it was published
// more than retention ago and the audit holds its event (FR-37): until then it is the recovery copy.
type Maintenance struct {
	keys      database.IdempotencyStore
	outbox    database.OutboxQueue
	retention time.Duration
	now       func() time.Time
}

// NewMaintenance returns the job.
func NewMaintenance(keys database.IdempotencyStore, outbox database.OutboxQueue, retention time.Duration, now func() time.Time) *Maintenance {
	return &Maintenance{keys: keys, outbox: outbox, retention: retention, now: now}
}

// Run cleans every interval until ctx ends. A failed round is logged and the next one tries again.
func (m *Maintenance) Run(ctx context.Context, every time.Duration) error {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := m.Clean(ctx); err != nil && ctx.Err() == nil {
			logger.FromContext(ctx).Warn("maintenance round failed", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// Clean deletes the idempotency keys that expired, then the outbox rows FR-37 allows, batch by batch.
func (m *Maintenance) Clean(ctx context.Context) error {
	now := m.now().UTC()
	deleted, err := m.keys.DeleteExpired(ctx, now)
	if err != nil {
		return err
	}
	if deleted > 0 {
		logger.FromContext(ctx).Info("expired idempotency keys deleted", zap.Int64("count", deleted))
	}
	var outboxDeleted int64
	for {
		batch, err := m.outbox.DeleteAudited(ctx, now.Add(-m.retention), outboxCleanupBatch)
		outboxDeleted += batch
		if err != nil || batch < outboxCleanupBatch {
			if outboxDeleted > 0 {
				logger.FromContext(ctx).Info("audited outbox rows deleted", zap.Int64("count", outboxDeleted))
			}
			return err
		}
	}
}
