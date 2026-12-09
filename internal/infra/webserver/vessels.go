package webserver

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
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

// Routes mounts the vessel routes, each behind its permission (Q22, Q24).
func (h *Vessels) Routes(r chi.Router) {
	read := r.With(middleware.Require(entity.PermVesselsRead))
	read.Get("/vessels", handlers.Handle(h.list))
	read.Get("/vessels/{id}", handlers.Handle(h.get))

	write := r.With(middleware.Require(entity.PermVesselsWrite))
	write.Post("/vessels", handlers.Handle(h.create))
	write.Patch("/vessels/{id}", handlers.Handle(h.edit))

	r.With(middleware.Require(entity.PermVesselsDelete)).Delete("/vessels/{id}", handlers.Handle(h.delete))

	location := r.With(middleware.Require(entity.PermVesselsLocation))
	location.Put("/vessels/{id}/location", handlers.Handle(h.move))
	location.Post("/vessels/{id}/positions/{position_id}/correction", handlers.Handle(h.correct))
}

func (h *Vessels) list(w http.ResponseWriter, r *http.Request) error {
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

func (h *Vessels) get(w http.ResponseWriter, r *http.Request) error {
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

func (h *Vessels) create(w http.ResponseWriter, r *http.Request) error {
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

func (h *Vessels) edit(w http.ResponseWriter, r *http.Request) error {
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

func (h *Vessels) delete(w http.ResponseWriter, r *http.Request) error {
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

func (h *Vessels) move(w http.ResponseWriter, r *http.Request) error {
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

func (h *Vessels) correct(w http.ResponseWriter, r *http.Request) error {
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
