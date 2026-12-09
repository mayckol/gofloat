package handlers

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
)

// Tracking serves a cargo's history. Each handler: parse, call the service, send.
type Tracking struct {
	svc *service.Tracking
}

// NewTracking returns the tracking handlers.
func NewTracking(svc *service.Tracking) *Tracking { return &Tracking{svc: svc} }

// List answers GET /cargoes/{id}/tracking.
func (h *Tracking) List(w http.ResponseWriter, r *http.Request) error {
	var in dto.ListHistoryIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	page, err := h.svc.History(r.Context(), p, in.CargoID(), in.Query())
	if err != nil {
		return err
	}
	return dto.HistoryList(page).Send(w)
}

// Create answers POST /cargoes/{id}/tracking.
func (h *Tracking) Create(w http.ResponseWriter, r *http.Request) error {
	var in dto.ReportTrackingIn
	if err := in.Parse(r); err != nil {
		return err
	}
	p, _ := entity.PrincipalFrom(r.Context())
	answer, err := h.svc.Add(r.Context(), p, in.CargoID(), in.Report(), in.Key(), dto.ReportAnswer)
	if err != nil {
		return err
	}
	return dto.Answered(answer).Send(w)
}
