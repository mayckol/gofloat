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
	r.With(middleware.Require(entity.PermFacilitiesRead)).Get("/facilities/{code}", handlers.Handle(h.get))
	r.With(middleware.Require(entity.PermFacilitiesWrite)).Post("/facilities", handlers.Handle(h.create))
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
