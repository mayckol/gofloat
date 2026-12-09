package httpx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/mayckol/gofloat/internal/entity"
)

// JSONOptions adds optional headers to a JSON success response.
type JSONOptions struct {
	// Version, when above zero, is sent as the quoted ETag.
	Version int64
	// Location, when not empty, is sent as the Location header.
	Location string
}

// JSON writes v as a JSON body with the given status. v is encoded first: when that fails, the error is
// returned and nothing is written, so Handle can still answer 500.
func JSON(w http.ResponseWriter, status int, v any, opts JSONOptions) error {
	answer, err := Encode(status, v, opts)
	if err != nil {
		return err
	}
	return Send(w, answer)
}

// Encode turns v and its headers into an answer, ready to send now or to keep for a retry (Q16).
func Encode(status int, v any, opts JSONOptions) (entity.Answer, error) {
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(v); err != nil {
		return entity.Answer{}, err
	}
	headers := map[string]string{}
	if opts.Version > 0 {
		headers["ETag"] = `"` + strconv.FormatInt(opts.Version, 10) + `"`
	}
	if opts.Location != "" {
		headers["Location"] = opts.Location
	}
	return entity.Answer{Status: status, Headers: headers, Body: body.Bytes()}, nil
}

// Send writes a JSON answer. The headers are set before the status is written, otherwise net/http drops them.
func Send(w http.ResponseWriter, a entity.Answer) error {
	w.Header().Set("Content-Type", "application/json")
	for name, value := range a.Headers {
		w.Header().Set(name, value)
	}
	w.WriteHeader(a.Status)
	_, err := w.Write(a.Body)
	return err
}
