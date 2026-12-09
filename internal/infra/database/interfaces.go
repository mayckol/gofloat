package database

import (
	"context"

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
