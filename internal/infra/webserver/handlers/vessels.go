package handlers

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
)

// Vessels serves /vessels. Every handler parses its input, calls the service and sends the answer.
type Vessels struct {
	svc *service.Vessels
}

// NewVessels returns the vessel handlers on svc.
func NewVessels(svc *service.Vessels) *Vessels {
	return &Vessels{svc: svc}
}

// List answers GET /vessels.
func (h *Vessels) List(w http.ResponseWriter, r *http.Request) error {
	var in dto.ListVesselsIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	page, err := h.svc.List(r.Context(), p, in.Query())
	if err != nil {
		return err
	}
	return dto.VesselList(page).Send(w)
}

// Get answers GET /vessels/{id}.
func (h *Vessels) Get(w http.ResponseWriter, r *http.Request) error {
	var in dto.VesselIDIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	v, err := h.svc.Get(r.Context(), p, in.VesselID())
	if err != nil {
		return err
	}
	return dto.VesselFound(v).Send(w)
}

// Create answers POST /vessels.
func (h *Vessels) Create(w http.ResponseWriter, r *http.Request) error {
	var in dto.CreateVesselIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	v, err := h.svc.Create(r.Context(), p, in.TrimmedName(), *in.CapacityTonnes, in.LocationOrNil())
	if err != nil {
		return err
	}
	return dto.VesselCreated(v).Send(w)
}

// Edit answers PATCH /vessels/{id}.
func (h *Vessels) Edit(w http.ResponseWriter, r *http.Request) error {
	var in dto.EditVesselIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	v, err := h.svc.Edit(r.Context(), p, in.VesselID(), in.Version, in.Changes())
	if err != nil {
		return err
	}
	return dto.VesselFound(v).Send(w)
}

// Delete answers DELETE /vessels/{id}.
func (h *Vessels) Delete(w http.ResponseWriter, r *http.Request) error {
	var in dto.DeleteVesselIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	if err := h.svc.Delete(r.Context(), p, in.VesselID(), in.Version); err != nil {
		return err
	}
	return dto.NoContent{}.Send(w)
}

// Move answers PUT /vessels/{id}/location.
func (h *Vessels) Move(w http.ResponseWriter, r *http.Request) error {
	var in dto.MoveVesselIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	v, err := h.svc.MoveTo(r.Context(), p, in.VesselID(), in.Version, in.NewLocation())
	if err != nil {
		return err
	}
	return dto.VesselFound(v).Send(w)
}

// Correct answers POST /vessels/{id}/positions/{position_id}/correction.
func (h *Vessels) Correct(w http.ResponseWriter, r *http.Request) error {
	var in dto.CorrectPositionIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	position, err := h.svc.CorrectPosition(r.Context(), p, in.VesselID(), in.Position(), in.Location.Location(), in.Note)
	if err != nil {
		return err
	}
	return dto.PositionCreated(position).Send(w)
}
