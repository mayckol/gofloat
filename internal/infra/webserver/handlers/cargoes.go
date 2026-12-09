package handlers

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/service"
)

type cargoService interface {
	List(context.Context, entity.Principal, database.CargoQuery) (service.CargoPage, error)
	Get(context.Context, entity.Principal, uuid.UUID) (entity.Cargo, error)
	Book(context.Context, entity.Principal, service.CargoBooking) (entity.Cargo, error)
	Edit(context.Context, entity.Principal, uuid.UUID, int64, service.CargoChanges) (entity.Cargo, error)
	Cancel(context.Context, entity.Principal, uuid.UUID, int64) (entity.Cargo, error)
}

// Cargoes serves the booking routes.
type Cargoes struct {
	svc cargoService
}

func NewCargoes(svc cargoService) *Cargoes { return &Cargoes{svc: svc} }

func (h *Cargoes) List(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "private, no-store")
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
	w.Header().Set("Cache-Control", "private, no-store")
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
	w.Header().Set("Cache-Control", "private, no-store")
	var in dto.CreateCargoIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	c, err := h.svc.Book(r.Context(), p, in.Booking())
	if err != nil {
		return err
	}
	return dto.CargoCreated(c).Send(w)
}

func (h *Cargoes) Edit(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "private, no-store")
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
	w.Header().Set("Cache-Control", "private, no-store")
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
