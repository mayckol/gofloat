package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/mayckol/gofloat/internal/entity"
)

// done names the resource whose detail an action shows after it succeeded, with a line saying what happened.
type done struct {
	kind  string // cargo, vessel or facility
	id    string
	flash string
}

// action runs one form: the API decides, with the role's key, and the demo checks nothing itself, so
// a 403, 409, 412, 422 or 428 is the API's own answer, shown next to the form. On success the detail
// of the resource replaces the panel, and data-changed reloads the lists and the map.
// Only htmx sends the HX-Request header, and a cross-site form cannot add it without a CORS preflight
// the demo never allows, so another site cannot make the demo act with its keys.
func (d *demo) action(fn func(r *http.Request, role entity.Role) (done, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("HX-Request") != "true" {
			http.Error(w, "Send this from the page.", http.StatusForbidden)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, "The form could not be read.", http.StatusBadRequest)
			return
		}
		role := roleOf(r)
		result, err := fn(r, role)
		if err != nil {
			d.renderProblem(w, r, err)
			return
		}
		w.Header().Set("HX-Retarget", "#detail")
		w.Header().Set("HX-Reswap", "innerHTML")
		w.Header().Set("HX-Trigger", "data-changed")
		switch result.kind {
		case "cargo":
			d.renderCargo(w, r, role, result.id, result.flash)
		case "vessel":
			d.renderVessel(w, r, role, result.id, result.flash)
		default:
			d.renderFacility(w, r, role, result.id, result.flash)
		}
	}
}

// fields copies the named form values that are not empty: a field left empty is left out, and the API
// says whether it was required. Numbers go as numbers; a value that is not one goes as text, so the API
// answers 422 for it instead of the demo checking it.
func fields(r *http.Request, names ...string) map[string]any {
	body := map[string]any{}
	for _, name := range names {
		value := r.PostFormValue(name)
		if value == "" {
			continue
		}
		body[name] = value
		if isNumberField(name) {
			if number, err := strconv.ParseFloat(value, 64); err == nil {
				body[name] = number
			}
		}
	}
	return body
}

func isNumberField(name string) bool {
	return strings.HasSuffix(name, "_tonnes") || strings.HasSuffix(name, "latitude") || strings.HasSuffix(name, "longitude")
}

// locationField is the location of a form: prefix_facility_code, prefix_latitude and prefix_longitude.
func locationField(r *http.Request, prefix string) map[string]any {
	loc := map[string]any{}
	for name, value := range fields(r, prefix+"_facility_code", prefix+"_latitude", prefix+"_longitude") {
		loc[name[len(prefix)+1:]] = value
	}
	return loc
}

func (d *demo) bookCargo(r *http.Request, role entity.Role) (done, error) {
	body := fields(r, "description", "weight_tonnes", "vessel_id")
	body["origin"] = locationField(r, "origin")
	body["destination"] = locationField(r, "destination")
	var c cargo
	err := d.api.do(r.Context(), role, call{method: http.MethodPost, path: "/cargoes", body: body, idempotencyKey: r.PostFormValue("idempotency_key")}, &c)
	return done{"cargo", c.ID, "Cargo booked: pending at version 1."}, err
}

func (d *demo) editCargo(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	body := fields(r, "description", "weight_tonnes", "vessel_id")
	for _, end := range []string{"origin", "destination"} {
		if loc := locationField(r, end); len(loc) > 0 {
			body[end] = loc
		}
	}
	var c cargo
	err := d.api.do(r.Context(), role, call{method: http.MethodPatch, path: "/cargoes/" + url.PathEscape(id), body: body, version: r.PostFormValue("version")}, &c)
	return done{"cargo", id, "Cargo saved: version " + strconv.Itoa(c.Version) + "."}, err
}

func (d *demo) cancelCargo(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	err := d.api.do(r.Context(), role, call{method: http.MethodPost, path: "/cargoes/" + url.PathEscape(id) + "/cancel", version: r.PostFormValue("version")}, nil)
	return done{"cargo", id, "Cargo cancelled."}, err
}

func (d *demo) changeStatus(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	status := r.PostFormValue("status")
	err := d.api.do(r.Context(), role, call{method: http.MethodPatch, path: "/cargoes/" + url.PathEscape(id) + "/status",
		body: map[string]any{"status": status}, version: r.PostFormValue("version")}, nil)
	return done{"cargo", id, "Status changed to " + status + "."}, err
}

// reportTracking adds a manual entry, or with corrects_id corrects one.
func (d *demo) reportTracking(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	body := fields(r, "note", "visibility", "corrects_id")
	body["location"] = locationField(r, "location")
	err := d.api.do(r.Context(), role, call{method: http.MethodPost, path: "/cargoes/" + url.PathEscape(id) + "/tracking",
		body: body, idempotencyKey: r.PostFormValue("idempotency_key")}, nil)
	flash := "Tracking entry added."
	if body["corrects_id"] != nil {
		flash = "Tracking entry corrected."
	}
	return done{"cargo", id, flash}, err
}

func (d *demo) registerVessel(r *http.Request, role entity.Role) (done, error) {
	body := fields(r, "name", "capacity_tonnes")
	if loc := locationField(r, "location"); len(loc) > 0 {
		body["location"] = loc
	}
	var v vessel
	err := d.api.do(r.Context(), role, call{method: http.MethodPost, path: "/vessels", body: body}, &v)
	return done{"vessel", v.ID, "Vessel registered."}, err
}

func (d *demo) editVessel(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	err := d.api.do(r.Context(), role, call{method: http.MethodPatch, path: "/vessels/" + url.PathEscape(id),
		body: fields(r, "name", "capacity_tonnes"), version: r.PostFormValue("version")}, nil)
	return done{"vessel", id, "Vessel saved."}, err
}

func (d *demo) moveVessel(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	err := d.api.do(r.Context(), role, call{method: http.MethodPut, path: "/vessels/" + url.PathEscape(id) + "/location",
		body: map[string]any{"location": locationField(r, "location")}, version: r.PostFormValue("version")}, nil)
	return done{"vessel", id, "Location reported: watch the ship glide there."}, err
}

func (d *demo) deleteVessel(r *http.Request, role entity.Role) (done, error) {
	id := r.PathValue("id")
	err := d.api.do(r.Context(), role, call{method: http.MethodDelete, path: "/vessels/" + url.PathEscape(id), version: r.PostFormValue("version")}, nil)
	return done{"vessel", id, "Vessel deleted (soft): it stays readable with its history."}, err
}

func (d *demo) addFacility(r *http.Request, role entity.Role) (done, error) {
	body := fields(r, "code", "unlocode", "name", "kind", "latitude", "longitude")
	var f facility
	err := d.api.do(r.Context(), role, call{method: http.MethodPost, path: "/facilities", body: body}, &f)
	return done{"facility", f.Code, "Facility added."}, err
}

// changeFacility deactivates or reactivates a facility.
func (d *demo) changeFacility(r *http.Request, role entity.Role) (done, error) {
	code, change := r.PathValue("code"), r.PathValue("change")
	if change != "deactivate" && change != "reactivate" {
		return done{}, &problem{Status: http.StatusNotFound, Title: "Not Found", Code: "demo.unknown_action"}
	}
	err := d.api.do(r.Context(), role, call{method: http.MethodPost, path: "/facilities/" + url.PathEscape(code) + "/" + change,
		version: r.PostFormValue("version")}, nil)
	return done{"facility", code, "Facility " + change + "d."}, err
}
