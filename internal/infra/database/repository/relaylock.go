package repository

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mayckol/gofloat/internal/infra/database"
	db "github.com/mayckol/gofloat/internal/infra/database/sqlc"
)

// relayLockKey names the session advisory lock that makes one worker replica the outbox relay.
const relayLockKey = 0x676f666c6f6174 // "gofloat"

// RelayLock is the advisory lock only one worker replica holds at a time, so events are published in
// outbox order. It lives on one pinned connection: when that connection drops, Postgres releases the
// lock, Held reports it and the next Acquire takes a fresh connection.
type RelayLock struct {
	pool *pgxpool.Pool
	conn *pgxpool.Conn
}

// NewRelayLock returns a lock that is not held.
func NewRelayLock(pool *pgxpool.Pool) *RelayLock {
	return &RelayLock{pool: pool}
}

// Acquire tries to take the lock without waiting and reports whether it holds it. A refused try gives
// the connection back, so Held stays false on a standby.
func (l *RelayLock) Acquire(ctx context.Context) (bool, error) {
	if l.conn == nil {
		conn, err := l.pool.Acquire(ctx)
		if err != nil {
			return false, database.TranslateError(err)
		}
		l.conn = conn
	}
	held, err := db.New(l.conn).TryRelayLock(ctx, relayLockKey)
	if err != nil {
		l.drop()
		return false, database.TranslateError(err)
	}
	if !held {
		l.conn.Release()
		l.conn = nil
	}
	return held, nil
}

// Held reports whether this replica took the lock and its pinned connection is still there.
func (l *RelayLock) Held(ctx context.Context) bool {
	if l.conn == nil {
		return false
	}
	if err := l.conn.Ping(ctx); err != nil {
		l.drop()
		return false
	}
	return true
}

// Release gives the lock and the connection back.
func (l *RelayLock) Release(ctx context.Context) {
	if l.conn == nil {
		return
	}
	if err := db.New(l.conn).ReleaseRelayLock(ctx, relayLockKey); err != nil {
		l.drop()
		return
	}
	l.conn.Release()
	l.conn = nil
}

// drop closes a connection that may still hold the lock, so the lock goes with it.
func (l *RelayLock) drop() {
	_ = l.conn.Conn().Close(context.Background())
	l.conn.Release()
	l.conn = nil
}
