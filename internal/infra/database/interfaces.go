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
