// Package routes maps each /api/v1 path and method to its permission and its handler.
package routes

import (
	"github.com/go-chi/chi/v5"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

// Handlers are the handlers of every /api/v1 route.
type Handlers struct {
	Facilities *handlers.Facilities
	Vessels    *handlers.Vessels
	Cargoes    *handlers.Cargoes
	Tracking   *handlers.Tracking
}

// Mount returns what mounts every /api/v1 route, each behind its permission: the Routes of
// webserver.Options.
func Mount(h Handlers) func(r chi.Router) {
	return func(r chi.Router) {
		facilities(r, h.Facilities)
		vessels(r, h.Vessels)
		if h.Cargoes != nil {
			cargoes(r, h.Cargoes)
		}
		if h.Tracking != nil {
			tracking(r, h.Tracking)
		}
	}
}

func cargoes(r chi.Router, h *handlers.Cargoes) {
	read := r.With(middleware.Require(entity.PermCargoesRead))
	read.Get("/cargoes", httpx.Handle(h.List))
	read.Get("/cargoes/{id}", httpx.Handle(h.Get))

	write := r.With(middleware.Require(entity.PermCargoesWrite))
	write.Post("/cargoes", httpx.Handle(h.Create))
	write.Patch("/cargoes/{id}", httpx.Handle(h.Edit))
	write.Post("/cargoes/{id}/cancel", httpx.Handle(h.Cancel))

	r.With(middleware.Require(entity.PermCargoesStatus)).Patch("/cargoes/{id}/status", httpx.Handle(h.ChangeStatus))
}

func tracking(r chi.Router, h *handlers.Tracking) {
	r.With(middleware.Require(entity.PermTrackingRead)).Get("/cargoes/{id}/tracking", httpx.Handle(h.List))
	r.With(middleware.Require(entity.PermTrackingWrite)).Post("/cargoes/{id}/tracking", httpx.Handle(h.Create))
}

func facilities(r chi.Router, h *handlers.Facilities) {
	read := r.With(middleware.Require(entity.PermFacilitiesRead))
	read.Get("/facilities", httpx.Handle(h.List))
	read.Get("/facilities/{code}", httpx.Handle(h.Get))

	write := r.With(middleware.Require(entity.PermFacilitiesWrite))
	write.Post("/facilities", httpx.Handle(h.Create))
	write.Patch("/facilities/{code}", httpx.Handle(h.Edit))
	write.Post("/facilities/{code}/deactivate", httpx.Handle(h.Deactivate))
	write.Post("/facilities/{code}/reactivate", httpx.Handle(h.Reactivate))
}

// vessels: the location changes only through its own route (Q24).
func vessels(r chi.Router, h *handlers.Vessels) {
	read := r.With(middleware.Require(entity.PermVesselsRead))
	read.Get("/vessels", httpx.Handle(h.List))
	read.Get("/vessels/{id}", httpx.Handle(h.Get))

	write := r.With(middleware.Require(entity.PermVesselsWrite))
	write.Post("/vessels", httpx.Handle(h.Create))
	write.Patch("/vessels/{id}", httpx.Handle(h.Edit))

	r.With(middleware.Require(entity.PermVesselsDelete)).Delete("/vessels/{id}", httpx.Handle(h.Delete))

	location := r.With(middleware.Require(entity.PermVesselsLocation))
	location.Put("/vessels/{id}/location", httpx.Handle(h.Move))
	location.Post("/vessels/{id}/positions/{position_id}/correction", httpx.Handle(h.Correct))
}
