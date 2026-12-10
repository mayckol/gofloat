package handlers

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
)

// Cargoes serves the booking routes.
type Cargoes struct {
	svc *service.Cargoes
}

func NewCargoes(svc *service.Cargoes) *Cargoes { return &Cargoes{svc: svc} }

func (h *Cargoes) List(w http.ResponseWriter, r *http.Request) error {
	var in dto.ListCargoesIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	page, err := h.svc.List(r.Context(), p, in.Query())
	if err != nil {
		return err
	}
	return dto.CargoList(page).Send(w)
}

func (h *Cargoes) Get(w http.ResponseWriter, r *http.Request) error {
	var in dto.CargoIDIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	c, err := h.svc.Get(r.Context(), p, in.CargoID())
	if err != nil {
		return err
	}
	return dto.CargoFound(c).Send(w)
}

func (h *Cargoes) Create(w http.ResponseWriter, r *http.Request) error {
	var in dto.CreateCargoIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	answer, err := h.svc.Book(r.Context(), p, in.Booking(), in.Key(), dto.BookingAnswer)
	if err != nil {
		return err
	}
	return dto.Answered(answer).Send(w)
}

func (h *Cargoes) Edit(w http.ResponseWriter, r *http.Request) error {
	var in dto.EditCargoIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	c, err := h.svc.Edit(r.Context(), p, in.CargoID(), in.Version, in.Changes())
	if err != nil {
		return err
	}
	return dto.CargoFound(c).Send(w)
}

func (h *Cargoes) Cancel(w http.ResponseWriter, r *http.Request) error {
	var in dto.CancelCargoIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	c, err := h.svc.Cancel(r.Context(), p, in.CargoID(), in.Version)
	if err != nil {
		return err
	}
	return dto.CargoFound(c).Send(w)
}

// ChangeStatus answers PATCH /cargoes/{id}/status.
func (h *Cargoes) ChangeStatus(w http.ResponseWriter, r *http.Request) error {
	var in dto.CargoStatusIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	c, err := h.svc.ChangeStatus(r.Context(), p, in.CargoID(), in.Version, entity.CargoStatus(in.Status))
	if err != nil {
		return err
	}
	return dto.CargoFound(c).Send(w)
}
