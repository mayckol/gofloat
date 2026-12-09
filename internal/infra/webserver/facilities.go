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

// Facilities serves /facilities. Every handler parses its input, calls the service and sends the answer.
type Facilities struct {
	svc *service.Facilities
}

// NewFacilities returns the facility handlers on svc.
func NewFacilities(svc *service.Facilities) *Facilities {
	return &Facilities{svc: svc}
}

// Routes mounts the facility routes, each behind its permission.
func (h *Facilities) Routes(r chi.Router) {
	read := r.With(middleware.Require(entity.PermFacilitiesRead))
	read.Get("/facilities", handlers.Handle(h.list))
	read.Get("/facilities/{code}", handlers.Handle(h.get))

	write := r.With(middleware.Require(entity.PermFacilitiesWrite))
	write.Post("/facilities", handlers.Handle(h.create))
	write.Patch("/facilities/{code}", handlers.Handle(h.edit))
	write.Post("/facilities/{code}/deactivate", handlers.Handle(h.deactivate))
	write.Post("/facilities/{code}/reactivate", handlers.Handle(h.reactivate))
}

func (h *Facilities) list(w http.ResponseWriter, r *http.Request) error {
	var in dto.ListFacilitiesIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	page, err := h.svc.List(r.Context(), p, in.Query())
	if err != nil {
		return err
	}
	return dto.FacilityList(page).Send(w)
}

func (h *Facilities) get(w http.ResponseWriter, r *http.Request) error {
	var in dto.GetFacilityIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	f, err := h.svc.Get(r.Context(), p, in.Code)
	if err != nil {
		return err
	}
	return dto.FacilityFound(f).Send(w)
}

func (h *Facilities) create(w http.ResponseWriter, r *http.Request) error {
	var in dto.CreateFacilityIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	f, err := h.svc.Create(r.Context(), p, in.Facility())
	if err != nil {
		return err
	}
	return dto.FacilityCreated(f).Send(w)
}

func (h *Facilities) edit(w http.ResponseWriter, r *http.Request) error {
	var in dto.EditFacilityIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	f, err := h.svc.Edit(r.Context(), p, in.Code, in.Version, in.Changes())
	if err != nil {
		return err
	}
	return dto.FacilityFound(f).Send(w)
}

func (h *Facilities) deactivate(w http.ResponseWriter, r *http.Request) error {
	var in dto.FacilityVersionIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	f, err := h.svc.Deactivate(r.Context(), p, in.Code, in.Version)
	if err != nil {
		return err
	}
	return dto.FacilityFound(f).Send(w)
}

func (h *Facilities) reactivate(w http.ResponseWriter, r *http.Request) error {
	var in dto.FacilityVersionIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	f, err := h.svc.Reactivate(r.Context(), p, in.Code, in.Version)
	if err != nil {
		return err
	}
	return dto.FacilityFound(f).Send(w)
}
