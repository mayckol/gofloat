package service

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/pkg/apperr"
)

var (
	errKeyInProgress = &apperr.Error{Kind: apperr.ErrInProgress, Code: "idempotency.in_progress",
		Detail: "A request with this Idempotency-Key is still running. Retry it shortly."}
	errKeyReused = &apperr.Error{Kind: apperr.ErrValidation, Code: "idempotency.key_reused",
		Detail: "This Idempotency-Key was already used with a different body."}
)

// once runs work and turns its result into the answer, in one transaction. With a key (Q16) it first
// claims the key for p: a live key with the same body gives back the stored answer without running work,
// a different body is refused. A fresh claim stores the answer as the last statement, so the key exists
// only once the work committed, and an answer that failed leaves no key behind.
func once[T any](ctx context.Context, tx database.TxManager, keys database.IdempotencyStore, now time.Time,
	p entity.Principal, key *entity.IdempotencyKey,
	work func(ctx context.Context) (T, error), answer func(T) (entity.Answer, error),
) (entity.Answer, error) {
	var out entity.Answer
	err := tx.WithTx(ctx, func(ctx context.Context) error {
		if key != nil {
			stored, claimed, err := keys.Claim(ctx, p.ID, *key, now)
			if errors.Is(err, database.ErrLockTimeout) {
				return errKeyInProgress
			}
			if err != nil {
				return err
			}
			if !claimed {
				if !bytes.Equal(stored.RequestHash, key.RequestHash) {
					return errKeyReused
				}
				out = stored.Answer
				return nil
			}
		}
		result, err := work(ctx)
		if err != nil {
			return err
		}
		if out, err = answer(result); err != nil || key == nil {
			return err
		}
		return keys.Store(ctx, p.ID, *key, out)
	})
	return out, err
}
