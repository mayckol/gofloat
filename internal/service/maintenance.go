package service

import (
	"context"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/logger"
)

// Maintenance removes technical data once its job is done (Q26). Correctness never depends on it:
// an expired idempotency key already counts as absent, so the job only gives the space back.
type Maintenance struct {
	keys database.IdempotencyStore
	now  func() time.Time
}

// NewMaintenance returns the job.
func NewMaintenance(keys database.IdempotencyStore, now func() time.Time) *Maintenance {
	return &Maintenance{keys: keys, now: now}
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

// Clean deletes the idempotency keys that expired.
func (m *Maintenance) Clean(ctx context.Context) error {
	deleted, err := m.keys.DeleteExpired(ctx, m.now().UTC())
	if err != nil {
		return err
	}
	if deleted > 0 {
		logger.FromContext(ctx).Info("expired idempotency keys deleted", zap.Int64("count", deleted))
	}
	return nil
}
