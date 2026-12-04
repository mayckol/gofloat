package handlers

import (
	"bytes"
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
// before the status is written, otherwise net/http drops them. v is encoded first: when that fails,
// the error is returned and nothing is written, so Handle can still answer 500.
func JSON(w http.ResponseWriter, status int, v any, opts JSONOptions) error {
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(v); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	if opts.Version > 0 {
		w.Header().Set("ETag", `"`+strconv.FormatInt(opts.Version, 10)+`"`)
	}
	if opts.Location != "" {
		w.Header().Set("Location", opts.Location)
	}
	w.WriteHeader(status)
	_, err := w.Write(body.Bytes())
	return err
}
