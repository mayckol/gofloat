package handlers

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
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

// List answers GET /facilities.
func (h *Facilities) List(w http.ResponseWriter, r *http.Request) error {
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

// Get answers GET /facilities/{code}.
func (h *Facilities) Get(w http.ResponseWriter, r *http.Request) error {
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

// Create answers POST /facilities.
func (h *Facilities) Create(w http.ResponseWriter, r *http.Request) error {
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

// Edit answers PATCH /facilities/{code}.
func (h *Facilities) Edit(w http.ResponseWriter, r *http.Request) error {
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

// Deactivate answers POST /facilities/{code}/deactivate.
func (h *Facilities) Deactivate(w http.ResponseWriter, r *http.Request) error {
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

// Reactivate answers POST /facilities/{code}/reactivate.
func (h *Facilities) Reactivate(w http.ResponseWriter, r *http.Request) error {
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
