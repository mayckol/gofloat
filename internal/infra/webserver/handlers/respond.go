package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// JSONOptions adds optional headers to a JSON success response.
type JSONOptions struct {
	// Version, when above zero, is sent as the quoted ETag.
	Version int64
	// Location, when not empty, is sent as the Location header.
	Location string
}

// JSON writes v as a JSON body with the given status. The headers are set
// before the status is written, otherwise net/http drops them.
func JSON(w http.ResponseWriter, status int, v any, opts JSONOptions) error {
	w.Header().Set("Content-Type", "application/json")
	if opts.Version > 0 {
		w.Header().Set("ETag", `"`+strconv.FormatInt(opts.Version, 10)+`"`)
	}
	if opts.Location != "" {
		w.Header().Set("Location", opts.Location)
	}
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(v)
}
