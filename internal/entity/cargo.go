package entity

import (
	"time"

	"github.com/google/uuid"
)

// CargoStatus is a shipment's state. Its values match the cargo_status database enum.
type CargoStatus string

const (
	CargoStatusPending   CargoStatus = "pending"
	CargoStatusInTransit CargoStatus = "in_transit"
	CargoStatusDelivered CargoStatus = "delivered"
	CargoStatusCancelled CargoStatus = "cancelled"
)

// Cargo is a vessel booking. Its endpoints retain their stored coordinates and optional facility
// codes. A locked Cargo includes OwnerRole for checking facility visibility on the owner's behalf.
type Cargo struct {
	ID            uuid.UUID
	Description   string
	WeightTonnes  float64
	Status        CargoStatus
	VesselID      uuid.UUID
	Origin        Location
	Destination   Location
	OwnerClientID uuid.UUID
	OwnerRole     Role
	Version       int64
	CreatedAt     time.Time
	CreatedBy     uuid.UUID
	UpdatedAt     time.Time
	UpdatedBy     uuid.UUID
}

// CanChangeStatusTo reports whether a status change may take c to status (FR-12): forward only, pending to
// in_transit to delivered. Cancelling is its own operation (FR-34).
func (c Cargo) CanChangeStatusTo(status CargoStatus) bool {
	return c.Status == CargoStatusPending && status == CargoStatusInTransit ||
		c.Status == CargoStatusInTransit && status == CargoStatusDelivered
}

// Closed reports whether c reached a final status: no tracking can be added to it.
func (c Cargo) Closed() bool {
	return c.Status == CargoStatusDelivered || c.Status == CargoStatusCancelled
}
