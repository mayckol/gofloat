package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/logger"
)

// roleCookie holds the role picked in the page: only its name, never a key.
const roleCookie = "demo_role"

// roles are the roles of the switcher, in its order, with what each sees and may do.
var roles = []roleOption{
	{entity.RoleViewer, "Viewer", "A customer system that cannot book: vessels without coordinates, public ports, and only its own cargo (none)."},
	{entity.RoleOperator, "Operator", "A customer system: books and edits its own cargo; sees a vessel only at a facility it may see, never its position at sea (Q34)."},
	{entity.RoleTracker, "Tracker", "A platform system: every cargo and exact coordinates; reports vessel positions, cargo status and tracking entries."},
	{entity.RoleFleetAdmin, "Fleet admin", "The platform's fleet desk: every cargo and coordinates; registers, edits, moves and deletes vessels, manages facilities."},
	{entity.RoleAdmin, "Admin", "Every permission an API client can have."},
}

type roleOption struct {
	Role    entity.Role
	Label   string
	Explain string
}

// nextStatus is the one status a cargo may move to with PATCH /cargoes/{id}/status.
var nextStatus = map[string]string{"pending": "in_transit", "in_transit": "delivered"}

type demo struct {
	api       *apiClient
	sea       *marine
	templates *template.Template
}

func newDemo(api *apiClient, sea *marine) (*demo, error) {
	templates, err := template.New("").Funcs(template.FuncMap{
		"json": func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		},
		"time": func(t time.Time) string { return t.UTC().Format("02 Jan 2006 15:04 UTC") },
		"text": func(s *string) string {
			if s == nil {
				return ""
			}
			return *s
		},
		"num":   func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) },
		"deref": func(f *float64) float64 { return *f },
		// dict passes several values to a shared template: dict "name" value "name" value...
		"dict": func(pairs ...any) map[string]any {
			m := make(map[string]any, len(pairs)/2)
			for i := 0; i+1 < len(pairs); i += 2 {
				m[pairs[i].(string)] = pairs[i+1]
			}
			return m
		},
	}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	return &demo{api: api, sea: sea, templates: templates}, nil
}

// view is what every template gets: the role, and Can to ask whether the role holds a permission.
type view struct {
	Role entity.Role
	// Flash is the line shown on top of a detail after an action succeeded.
	Flash string
}

func (v view) Can(permission string) bool {
	return v.Role.Has(entity.Permission(permission))
}

// roleOf is the role the browser picked, or viewer, the role with the fewest permissions.
func roleOf(r *http.Request) entity.Role {
	if c, err := r.Cookie(roleCookie); err == nil {
		if role, err := entity.ParseRole(c.Value); err == nil {
			return role
		}
	}
	return entity.RoleViewer
}

func roleOptionOf(role entity.Role) roleOption {
	i := slices.IndexFunc(roles, func(o roleOption) bool { return o.Role == role })
	return roles[i]
}

// render writes the template name with data, or a 500 when it fails, so a half page is never sent.
func (d *demo) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	var buf bytes.Buffer
	if err := d.templates.ExecuteTemplate(&buf, name, data); err != nil {
		logger.FromContext(r.Context()).Error("render template", zap.String("template", name), zap.Error(err))
		http.Error(w, "The page could not be rendered.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

// renderProblem shows a failed API call as a fragment: the problem's status, title, code and field
// errors, never the rest of the answer. It answers 200, so htmx swaps it in where the form asked.
func (d *demo) renderProblem(w http.ResponseWriter, r *http.Request, err error) {
	p := asProblem(err)
	if p.Code == "demo.api_unreachable" {
		logger.FromContext(r.Context()).Warn("call the api", zap.Error(err))
	}
	d.render(w, r, "problem", p)
}

func (d *demo) page(w http.ResponseWriter, r *http.Request) {
	role := roleOf(r)
	d.render(w, r, "page", struct {
		view
		Roles   []roleOption
		Current roleOption
	}{view{Role: role}, roles, roleOptionOf(role)})
}

// switchRole keeps the picked role in a cookie and tells every panel to load again as that role.
func (d *demo) switchRole(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("HX-Request") != "true" {
		http.Error(w, "Send this from the page.", http.StatusForbidden)
		return
	}
	role, err := entity.ParseRole(r.PostFormValue("role"))
	if err != nil {
		http.Error(w, "Unknown role.", http.StatusUnprocessableEntity)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: roleCookie, Value: string(role), Path: "/demo/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	w.Header().Set("HX-Trigger", "role-changed")
	d.render(w, r, "role-info", roleOptionOf(role))
}

// mapVessel is a vessel as the map script places it: at its coordinates when the role sees them,
// otherwise at its facility, otherwise not at all.
type mapVessel struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Lat      *float64 `json:"lat,omitempty"`
	Lng      *float64 `json:"lng,omitempty"`
	Facility *string  `json:"facility,omitempty"`
}

func (d *demo) vesselList(w http.ResponseWriter, r *http.Request) {
	role := roleOf(r)
	vessels, err := d.api.vessels(r.Context(), role)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	markers := make([]mapVessel, 0, len(vessels))
	for _, v := range vessels {
		m := mapVessel{ID: v.ID, Name: v.Name}
		if v.Location != nil {
			m.Lat, m.Lng, m.Facility = v.Location.Latitude, v.Location.Longitude, v.Location.FacilityCode
		}
		markers = append(markers, m)
	}
	d.render(w, r, "vessels", struct {
		view
		Vessels []vessel
		Markers []mapVessel
	}{view{Role: role}, vessels, markers})
}

func (d *demo) cargoList(w http.ResponseWriter, r *http.Request) {
	role := roleOf(r)
	cargoes, err := d.api.cargoes(r.Context(), role)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	d.render(w, r, "cargoes", struct {
		view
		Cargoes []cargo
	}{view{Role: role}, cargoes})
}

// mapFacility is a facility as the map script draws it.
type mapFacility struct {
	Code    string  `json:"code"`
	Name    string  `json:"name"`
	Lat     float64 `json:"lat"`
	Lng     float64 `json:"lng"`
	Private bool    `json:"private"`
	Active  bool    `json:"active"`
}

func (d *demo) facilityList(w http.ResponseWriter, r *http.Request) {
	role := roleOf(r)
	facilities, err := d.api.facilities(r.Context(), role)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	markers := make([]mapFacility, 0, len(facilities))
	for _, f := range facilities {
		markers = append(markers, mapFacility{Code: f.Code, Name: f.Name, Lat: f.Latitude, Lng: f.Longitude, Private: f.Owner != nil, Active: f.Active})
	}
	d.render(w, r, "facilities", struct {
		view
		Facilities []facility
		Markers    []mapFacility
	}{view{Role: role}, facilities, markers})
}

func (d *demo) vesselDetail(w http.ResponseWriter, r *http.Request) {
	d.renderVessel(w, r, roleOf(r), r.PathValue("id"), "")
}

func (d *demo) renderVessel(w http.ResponseWriter, r *http.Request, role entity.Role, id, flash string) {
	var v vessel
	if err := d.api.get(r.Context(), role, "/vessels/"+url.PathEscape(id), &v); err != nil {
		d.renderProblem(w, r, err)
		return
	}
	facilities, err := d.activeFacilities(r.Context(), role)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	d.render(w, r, "vessel", struct {
		view
		Vessel     vessel
		Facilities []facility
	}{view{Role: role, Flash: flash}, v, facilities})
}

// seaConditions shows the sea at the vessel: at its coordinates when the role sees them, otherwise at
// the facility the vessel is at. A vessel at sea with hidden coordinates gets none.
func (d *demo) seaConditions(w http.ResponseWriter, r *http.Request) {
	role := roleOf(r)
	var v vessel
	if err := d.api.get(r.Context(), role, "/vessels/"+url.PathEscape(r.PathValue("id")), &v); err != nil {
		d.renderProblem(w, r, err)
		return
	}
	data := struct {
		Place string
		State *seaState
	}{}
	lat, lng, place, err := d.spotOf(r.Context(), role, v.Location)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	data.Place = place
	if place != "" {
		state, err := d.sea.current(r.Context(), lat, lng)
		if err != nil {
			logger.FromContext(r.Context()).Warn("read sea conditions", zap.Error(err))
		} else if state.WaveHeight != nil {
			data.State = &state
		}
	}
	d.render(w, r, "sea", data)
}

// spotOf returns where to read the sea for a location, and a name for it; an empty name means nowhere.
func (d *demo) spotOf(ctx context.Context, role entity.Role, loc *location) (float64, float64, string, error) {
	switch {
	case loc == nil:
		return 0, 0, "", nil
	case loc.Latitude != nil && loc.Longitude != nil:
		return *loc.Latitude, *loc.Longitude, "the vessel's position", nil
	case loc.FacilityCode != nil:
		var f facility
		if err := d.api.get(ctx, role, "/facilities/"+url.PathEscape(*loc.FacilityCode), &f); err != nil {
			return 0, 0, "", err
		}
		return f.Latitude, f.Longitude, f.Name, nil
	}
	return 0, 0, "", nil
}

// routePoint is one point of a cargo's route: coordinates, or a facility the map script looks up.
type routePoint struct {
	Lat      *float64 `json:"lat,omitempty"`
	Lng      *float64 `json:"lng,omitempty"`
	Facility *string  `json:"facility,omitempty"`
}

type cargoRoute struct {
	Status      string       `json:"status"`
	VesselID    string       `json:"vessel_id"`
	Origin      [2]float64   `json:"origin"`
	Destination [2]float64   `json:"destination"`
	Points      []routePoint `json:"points"`
}

func (d *demo) cargoDetail(w http.ResponseWriter, r *http.Request) {
	d.renderCargo(w, r, roleOf(r), r.PathValue("id"), "")
}

func (d *demo) renderCargo(w http.ResponseWriter, r *http.Request, role entity.Role, id, flash string) {
	ctx := r.Context()
	var c cargo
	if err := d.api.get(ctx, role, "/cargoes/"+url.PathEscape(id), &c); err != nil {
		d.renderProblem(w, r, err)
		return
	}
	history, err := d.api.history(ctx, role, c.ID)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	vessels, err := d.api.vessels(ctx, role)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	facilities, err := d.activeFacilities(ctx, role)
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	route := cargoRoute{
		Status: c.Status, VesselID: c.VesselID,
		Origin:      [2]float64{c.Origin.Latitude, c.Origin.Longitude},
		Destination: [2]float64{c.Destination.Latitude, c.Destination.Longitude},
	}
	for _, item := range history {
		// A corrected entry is wrong: its correction, right after it, holds the real place (Q41).
		if item.CorrectedBy == "" && item.Location != nil && (item.Location.Latitude != nil || item.Location.FacilityCode != nil) {
			route.Points = append(route.Points, routePoint{Lat: item.Location.Latitude, Lng: item.Location.Longitude, Facility: item.Location.FacilityCode})
		}
	}
	vesselName := c.VesselID
	if i := slices.IndexFunc(vessels, func(v vessel) bool { return v.ID == c.VesselID }); i >= 0 {
		vesselName = vessels[i].Name
	}
	d.render(w, r, "cargo", struct {
		view
		Cargo          cargo
		VesselName     string
		NextStatus     string
		History        []historyItem
		Route          cargoRoute
		Vessels        []vessel
		Facilities     []facility
		IdempotencyKey string
	}{view{Role: role, Flash: flash}, c, vesselName, nextStatus[c.Status], history, route, vessels, facilities, uuid.NewString()})
}

func (d *demo) facilityDetail(w http.ResponseWriter, r *http.Request) {
	d.renderFacility(w, r, roleOf(r), r.PathValue("code"), "")
}

func (d *demo) renderFacility(w http.ResponseWriter, r *http.Request, role entity.Role, code, flash string) {
	var f facility
	if err := d.api.get(r.Context(), role, "/facilities/"+url.PathEscape(code), &f); err != nil {
		d.renderProblem(w, r, err)
		return
	}
	d.render(w, r, "facility", struct {
		view
		Facility facility
	}{view{Role: role, Flash: flash}, f})
}

// newForm shows the form that books a cargo, registers a vessel or adds a facility.
func (d *demo) newForm(w http.ResponseWriter, r *http.Request) {
	role := roleOf(r)
	kind := r.PathValue("kind")
	if kind != "cargo" && kind != "vessel" && kind != "facility" {
		http.NotFound(w, r)
		return
	}
	data := struct {
		view
		Vessels        []vessel
		Facilities     []facility
		IdempotencyKey string
	}{view: view{Role: role}, IdempotencyKey: uuid.NewString()}
	var err error
	if kind == "cargo" {
		data.Vessels, err = d.api.vessels(r.Context(), role)
	}
	if err == nil && kind != "facility" {
		data.Facilities, err = d.activeFacilities(r.Context(), role)
	}
	if err != nil {
		d.renderProblem(w, r, err)
		return
	}
	d.render(w, r, "new-"+kind, data)
}

// activeFacilities are the facilities a form may offer: a deactivated one is refused in a location.
func (d *demo) activeFacilities(ctx context.Context, role entity.Role) ([]facility, error) {
	facilities, err := d.api.facilities(ctx, role)
	return slices.DeleteFunc(facilities, func(f facility) bool { return !f.Active }), err
}
