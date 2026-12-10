package database

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
)

// TxManager runs several repository calls in one transaction. Services own transactions; handlers
// never open one.
type TxManager interface {
	// WithTx runs fn in a transaction carried by the ctx it passes to fn. The transaction commits
	// when fn returns nil, and rolls back when fn returns an error, which WithTx returns unchanged,
	// or panics. A WithTx inside fn joins the outer transaction.
	WithTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// FacilityStore reads and writes facilities. FacilityRepository implements it.
type FacilityStore interface {
	Get(ctx context.Context, code string) (entity.Facility, error)
	// LockForShare keeps the facility stable until the current transaction ends.
	LockForShare(ctx context.Context, code string) (entity.Facility, error)
	List(ctx context.Context, q FacilityQuery) ([]entity.Facility, error)
	Insert(ctx context.Context, f entity.Facility) (entity.Facility, error)
	Update(ctx context.Context, f entity.Facility) (entity.Facility, error)
}

// VesselStore reads and writes vessels and their position log. VesselRepository implements it.
type VesselStore interface {
	Get(ctx context.Context, id uuid.UUID) (entity.Vessel, error)
	Lock(ctx context.Context, id uuid.UUID) (entity.Vessel, error)
	List(ctx context.Context, q VesselQuery) ([]entity.Vessel, error)
	Insert(ctx context.Context, v entity.Vessel) error
	Update(ctx context.Context, v entity.Vessel) error
	InsertPosition(ctx context.Context, p entity.VesselPosition) error
	Position(ctx context.Context, vesselID, id uuid.UUID) (entity.VesselPosition, error)
	LatestPosition(ctx context.Context, vesselID uuid.UUID) (entity.VesselPosition, error)
	// ActiveLoad returns the exact load in thousandths of a tonne across all owners. A non-nil
	// excludeCargoID omits that cargo. Call inside WithTx after Lock on the same vessel.
	ActiveLoad(ctx context.Context, vesselID uuid.UUID, excludeCargoID *uuid.UUID) (int64, error)
}

// FacilityQuery selects one page of facilities, sorted by code.
type FacilityQuery struct {
	// AfterCode starts the page after this code; empty starts at the first.
	AfterCode string
	// Kind keeps only this kind; empty keeps every kind.
	Kind string
	// IncludeInactive keeps deactivated facilities too.
	IncludeInactive bool
	// VisibleTo keeps only the public facilities and those of this client; nil keeps every owner's.
	VisibleTo *uuid.UUID
	Limit     int
}

// VesselQuery selects one page of vessels, newest first, after the vessel (AfterCreatedAt, AfterID).
// A zero AfterCreatedAt starts at the newest.
type VesselQuery struct {
	AfterCreatedAt time.Time
	AfterID        uuid.UUID
	IncludeDeleted bool
	Limit          int
}

// CargoStore reads and writes cargo. owner limits a call to the cargo of that client; nil means the
// cargo of every client. The service decides which one a caller gets (Q28). by is the client that makes
// the change (Q27).
type CargoStore interface {
	Get(ctx context.Context, owner *uuid.UUID, id uuid.UUID) (entity.Cargo, error)
	// Lock holds a cargo row within owner's scope for the rest of the transaction. Call inside WithTx.
	Lock(ctx context.Context, owner *uuid.UUID, id uuid.UUID) (entity.Cargo, error)
	List(ctx context.Context, owner *uuid.UUID, q CargoQuery) ([]entity.Cargo, error)
	// Insert starts a pending booking owned by and attributed to by. Call inside WithTx after
	// locking the target vessel and checking its capacity.
	Insert(ctx context.Context, by uuid.UUID, c entity.Cargo) (entity.Cargo, error)
	// Update writes the mutable fields at c.Version and records by as updater. Call inside WithTx
	// with the cargo and any affected vessel rows locked.
	Update(ctx context.Context, owner *uuid.UUID, by uuid.UUID, c entity.Cargo) (entity.Cargo, error)
}

// CargoQuery selects one page of cargo, newest first by (created_at, id). A zero AfterCreatedAt
// starts at the newest row. A nil VesselID or empty Status leaves that filter unset.
type CargoQuery struct {
	AfterCreatedAt time.Time
	AfterID        uuid.UUID
	Status         entity.CargoStatus
	VesselID       *uuid.UUID
	Limit          int
}

// TrackingStore writes and reads cargo histories. Entries are add-only (A4).
type TrackingStore interface {
	Insert(ctx context.Context, e entity.TrackingEntry) error
	// Get returns the entry id of cargo cargoID, ErrNotFound when the cargo has no such entry.
	Get(ctx context.Context, cargoID, id uuid.UUID) (entity.TrackingEntry, error)
	History(ctx context.Context, q HistoryQuery) ([]entity.HistoryItem, error)
}

// HistoryQuery selects one page of a cargo's history, oldest first by (recorded_at, id), after the key
// (AfterRecordedAt, AfterID); the zero key starts at the oldest. CustomerOnly reads only what the
// customer view may show (Q34): customer entries, nothing corrected.
type HistoryQuery struct {
	CargoID         uuid.UUID
	AfterRecordedAt time.Time
	AfterID         uuid.UUID
	CustomerOnly    bool
	Limit           int
}

// OutboxStore queues status events for the relay (Q8). Call Insert inside the status change's WithTx.
type OutboxStore interface {
	Insert(ctx context.Context, e entity.StatusEvent) error
}

// OutboxMessage is one queued event as the relay publishes it.
type OutboxMessage struct {
	ID      int64
	EventID uuid.UUID
	CargoID uuid.UUID // the Kafka key
	Type    string
	Payload []byte
	// TraceContext is the W3C trace context of the request that queued the event.
	TraceContext map[string]string
}

// OutboxLag is how far publication is behind. A nil time means nothing is behind.
type OutboxLag struct {
	Unpublished       int64
	OldestUnpublished *time.Time // created_at of the oldest unpublished event
}

// OutboxQueue is the worker's side of the outbox: publish it, recover from it and clean it (Q26).
// OutboxRepository implements it.
type OutboxQueue interface {
	// Unpublished returns up to limit unpublished events in id order.
	Unpublished(ctx context.Context, limit int) ([]OutboxMessage, error)
	// MarkPublished sets published_at on the rows with ids that are not marked yet.
	MarkPublished(ctx context.Context, ids []int64, at time.Time) error
	// Unaudited returns up to limit published events the audit misses, in id order, after afterID and
	// up to throughID.
	Unaudited(ctx context.Context, afterID, throughID int64, limit int) ([]OutboxMessage, error)
	// DeleteAudited deletes up to limit rows published before publishedBefore that the audit holds (FR-37).
	DeleteAudited(ctx context.Context, publishedBefore time.Time, limit int) (int64, error)
	Lag(ctx context.Context) (OutboxLag, error)
	// OldestUnaudited returns published_at of the oldest published event missing from the audit, nil
	// when the audit holds them all. It reads the whole outbox and audit (Q38).
	OldestUnaudited(ctx context.Context) (*time.Time, error)
}

// SessionLock is a lock one process holds at a time, such as the relay's advisory lock.
type SessionLock interface {
	// Acquire tries to take the lock without waiting and reports whether it holds it.
	Acquire(ctx context.Context) (bool, error)
	// Held reports whether the lock is still held; a lost connection loses it.
	Held(ctx context.Context) bool
	Release(ctx context.Context)
}

// AuditStore keeps the permanent audit of status events. AuditRepository implements it.
type AuditStore interface {
	// Insert stores e once: a second insert of the same event_id stores nothing and reports false.
	Insert(ctx context.Context, e entity.StatusEvent, receivedAt time.Time) (bool, error)
}

// StoredKey is a live idempotency key: the hash of the body it was used with and the answer it gave.
type StoredKey struct {
	RequestHash []byte
	Answer      entity.Answer
}

// IdempotencyStore keeps the answers retries replay (Q16). IdempotencyRepository implements it.
type IdempotencyStore interface {
	// Claim takes key for client in the caller's transaction and reports claimed. When a live row holds
	// the key, claimed is false and stored is that row. Another transaction's claim makes it wait at most
	// 2 s, then fail with ErrLockTimeout; the lock timeout of the transaction is the same afterwards.
	Claim(ctx context.Context, client uuid.UUID, key entity.IdempotencyKey, now time.Time) (stored StoredKey, claimed bool, err error)
	// Store saves the answer of a key claimed in the same transaction.
	Store(ctx context.Context, client uuid.UUID, key entity.IdempotencyKey, answer entity.Answer) error
	// DeleteExpired removes the keys expired at now and returns how many.
	DeleteExpired(ctx context.Context, now time.Time) (int64, error)
}
