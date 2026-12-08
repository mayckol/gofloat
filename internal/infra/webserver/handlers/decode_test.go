package handlers_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	z "github.com/Oudwins/zog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

type location struct {
	Latitude  float64 `json:"latitude" zog:"latitude"`
	Longitude float64 `json:"longitude" zog:"longitude"`
}

// shipID has its own text parser, as a UUID does.
type shipID [4]byte

func (s *shipID) UnmarshalText(text []byte) error {
	copy(s[:], text)
	return nil
}

// vesselBody is a request type with a field of every Go type the wrong-type table names.
type vesselBody struct {
	Name           string            `json:"name" zog:"name"`
	CapacityTonnes float64           `json:"capacity_tonnes" zog:"capacity_tonnes"`
	Crew           int               `json:"crew" zog:"crew"`
	ID             shipID            `json:"id" zog:"id"`
	Active         bool              `json:"active" zog:"active"`
	Tags           []string          `json:"tags" zog:"tags"`
	Attributes     map[string]string `json:"attributes" zog:"attributes"`
	Bounds         [2]float64        `json:"bounds" zog:"bounds"`
	Location       *location         `json:"location" zog:"location"`
}

func (vesselBody) Schema() *z.StructSchema {
	return z.Struct(z.Shape{
		"Name":           z.String().Required(z.Message("is required")),
		"CapacityTonnes": z.Float64().GT(0, z.Message("must be greater than 0")),
		"Location": z.Ptr(z.Struct(z.Shape{
			"Latitude": z.Float64().GTE(-90, z.Message("must be at least -90")),
		})),
	})
}

const bigLimit = 1 << 20

type requestDecoder func(*http.Request, handlers.RequestBody) error

var vesselDecoders = map[string]requestDecoder{
	"Decode":       handlers.Decode,
	"DecodeObject": handlers.DecodeObject,
}

// decodeVessel runs the decoder through Handle with a request body capped at limit bytes, as a route does.
func decodeVessel(t *testing.T, decode requestDecoder, body io.Reader, limit int64) (*httptest.ResponseRecorder, vesselBody) {
	t.Helper()
	var dst vesselBody
	rec, _ := handle(t, context.Background(), func(w http.ResponseWriter, r *http.Request) error {
		r.Header.Set("Content-Type", "application/json")
		r.Body = http.MaxBytesReader(w, io.NopCloser(body), limit)
		return decode(r, &dst)
	})
	return rec, dst
}

func TestDecodeAnswers400ForABodyThatIsNotOneJSONObject(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantDetail string
	}{
		{"malformed JSON", `{"name":`, "The request body is not valid JSON."},
		{"empty body", ``, "The request body is not valid JSON."},
		{"second JSON value", `{"name":"a"}{"name":"b"}`, "The request body is not valid JSON."},
		{"garbage after the value", `{"name":"a"} x`, "The request body is not valid JSON."},
		{"unknown field is named", `{"name":"a","colour":"red"}`, `Unknown field "colour".`},
		{"top-level array", `[{"name":"a"}]`, "The request body must be an object."},
		{"top-level string", `"a"`, "The request body must be an object."},
	}
	for name, decode := range vesselDecoders {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				rec, _ := decodeVessel(t, decode, strings.NewReader(tt.body), bigLimit)

				assert.Equal(t, http.StatusBadRequest, rec.Code)
				assert.Equal(t, wantProblem(400, "Bad Request", "request.malformed", tt.wantDetail), problemBody(t, rec))
			})
		}
	}
}

func TestDecodeNullRequiresObjectOnlyWhenOptedIn(t *testing.T) {
	validation := wantProblem(422, "Unprocessable Entity", "validation.failed", "The request body has invalid fields.")
	validation["errors"] = fieldErrors("name", "is required")
	tests := []struct {
		name       string
		decode     requestDecoder
		wantStatus int
		want       map[string]any
	}{
		{"Decode", handlers.Decode, http.StatusUnprocessableEntity, validation},
		{"DecodeObject", handlers.DecodeObject, http.StatusBadRequest,
			wantProblem(400, "Bad Request", "request.malformed", "The request body must be an object.")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, _ := decodeVessel(t, tt.decode, strings.NewReader("null"), bigLimit)

			assert.Equal(t, tt.wantStatus, rec.Code)
			assert.Equal(t, tt.want, problemBody(t, rec))
		})
	}
}

func TestDecodeObjectRequiresExactNamesInNestedObjects(t *testing.T) {
	body := `{"name":"Aurora","location":{"Latitude":10}}`

	rec, dst := decodeVessel(t, handlers.Decode, strings.NewReader(body), bigLimit)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, &location{Latitude: 10}, dst.Location)

	rec, _ = decodeVessel(t, handlers.DecodeObject, strings.NewReader(body), bigLimit)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, wantProblem(400, "Bad Request", "request.malformed", `Unknown field "Latitude".`), problemBody(t, rec))
}

func TestDecodeAnswers422WithTheFieldsTheClientSent(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		rejected string
		want     []any
	}{
		{"float field gets a string", `{"capacity_tonnes":"very-heavy"}`, "very-heavy",
			fieldErrors("capacity_tonnes", "must be a number")},
		{"integer field gets a fraction", `{"crew":3.5}`, "3.5",
			fieldErrors("crew", "must be a whole number")},
		{"string field gets a number", `{"name":98765}`, "98765",
			fieldErrors("name", "must be a string")},
		{"field with a text parser gets a number", `{"id":31337}`, "31337",
			fieldErrors("id", "must be a string")},
		{"bool field gets a string", `{"active":"maybe"}`, "maybe",
			fieldErrors("active", "must be true or false")},
		{"struct field gets a string", `{"location":"harbour"}`, "harbour",
			fieldErrors("location", "must be an object")},
		{"map field gets a string", `{"attributes":"harbour"}`, "harbour",
			fieldErrors("attributes", "must be an object")},
		{"slice field gets a string", `{"tags":"harbour"}`, "harbour",
			fieldErrors("tags", "must be an array")},
		{"array field gets a string", `{"bounds":"harbour"}`, "harbour",
			fieldErrors("bounds", "must be an array")},
		{"nested field is named by its whole path", `{"location":{"latitude":"north-pole"}}`, "north-pole",
			fieldErrors("location.latitude", "must be a number")},
		{"a wrong type hides the schema rules", `{"name":"","capacity_tonnes":"very-heavy"}`, "very-heavy",
			fieldErrors("capacity_tonnes", "must be a number")},
		{"schema rules list every invalid field by JSON name", `{"name":"","capacity_tonnes":-7}`, "-7",
			fieldErrors("capacity_tonnes", "must be greater than 0", "name", "is required")},
		{"nested schema rule is named by its whole path", `{"name":"a","capacity_tonnes":5,"location":{"latitude":-95}}`, "-95",
			fieldErrors("location.latitude", "must be at least -90")},
	}
	for name, decode := range vesselDecoders {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				rec, _ := decodeVessel(t, decode, strings.NewReader(tt.body), bigLimit)

				assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
				want := wantProblem(422, "Unprocessable Entity", "validation.failed", "The request body has invalid fields.")
				want["errors"] = tt.want
				assert.Equal(t, want, problemBody(t, rec))
				assert.NotContains(t, rec.Body.String(), tt.rejected, "no message may hold the rejected value")
			})
		}
	}
}

// fieldErrors builds the errors list of a 422 body from field and message pairs.
func fieldErrors(pairs ...string) []any {
	list := []any{}
	for i := 0; i < len(pairs); i += 2 {
		list = append(list, map[string]any{"field": pairs[i], "message": pairs[i+1]})
	}
	return list
}

func TestDecodeFillsDstAndWritesNothingForAValidBody(t *testing.T) {
	body := " \t\r\n" + `{"name":"Aurora","capacity_tonnes":12.5,"crew":3,"active":true,"attributes":null,"location":{"latitude":10,"longitude":-20}}`

	for name, decode := range vesselDecoders {
		t.Run(name, func(t *testing.T) {
			rec, dst := decodeVessel(t, decode, strings.NewReader(body), bigLimit)

			assert.Equal(t, vesselBody{
				Name: "Aurora", CapacityTonnes: 12.5, Crew: 3, Active: true,
				Location: &location{Latitude: 10, Longitude: -20},
			}, dst)
			assert.Empty(t, rec.Body.String())
			assert.Empty(t, rec.Header().Get("Content-Type"))
		})
	}
}

func TestDecodeAppliesTheBodyLimitToTheLastByte(t *testing.T) {
	body := ` {"name":"Aurora","capacity_tonnes":5}`
	tests := []struct {
		name       string
		body       string
		limit      int64
		wantStatus int
	}{
		{"exactly the limit decodes", body, int64(len(body)), http.StatusOK},
		{"limit reached before the value", " " + body, 2, http.StatusRequestEntityTooLarge},
		{"one byte over after the value", body + " ", int64(len(body)), http.StatusRequestEntityTooLarge},
		{"one byte over inside the value", strings.Replace(body, "Aurora", "Auroras", 1), int64(len(body)), http.StatusRequestEntityTooLarge},
		{"one byte over inside a top-level array", `[1]`, 2, http.StatusRequestEntityTooLarge},
		{"one byte over after null", "null  ", 5, http.StatusRequestEntityTooLarge},
	}
	for name, decode := range vesselDecoders {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				rec, dst := decodeVessel(t, decode, strings.NewReader(tt.body), tt.limit)

				assert.Equal(t, tt.wantStatus, rec.Code)
				if tt.wantStatus == http.StatusOK {
					assert.Equal(t, "Aurora", dst.Name)
					return
				}
				assert.Equal(t, wantProblem(http.StatusRequestEntityTooLarge, http.StatusText(http.StatusRequestEntityTooLarge), "request.too_large", "The request body is too large."), problemBody(t, rec))
			})
		}
	}
}

// cutReader returns its data and then err, as a connection does once its read deadline has passed.
type cutReader struct {
	data string
	err  error
}

func (c *cutReader) Read(p []byte) (int, error) {
	if c.data == "" {
		return 0, c.err
	}
	n := copy(p, c.data)
	c.data = c.data[n:]
	return n, nil
}

func TestDecodeLeavesAReadCutByTheDeadlineToAnswer503(t *testing.T) {
	deadline := fmt.Errorf("read tcp 127.0.0.1:8080: i/o timeout: %w", os.ErrDeadlineExceeded)
	tests := []struct {
		name string
		data string
	}{
		{"before the first value", " \t"},
		{"inside the value", `{"name":"Auro`},
		{"after the first value", `{"name":"Aurora"}`},
		{"inside a top-level array", `[1`},
		{"after null", "null "},
	}
	for name, decode := range vesselDecoders {
		for _, tt := range tests {
			t.Run(name+"/"+tt.name, func(t *testing.T) {
				rec, _ := decodeVessel(t, decode, &cutReader{data: tt.data, err: deadline}, bigLimit)

				assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
				assert.Equal(t, "1", rec.Header().Get("Retry-After"))
				body := problemBody(t, rec)
				assert.Equal(t, "request.timeout", body["code"])
			})
		}
	}
}

func TestDecodeAnswers400ForAReadThatFailsForAnotherReason(t *testing.T) {
	for name, decode := range vesselDecoders {
		t.Run(name, func(t *testing.T) {
			rec, _ := decodeVessel(t, decode, &cutReader{data: `{"name":"Auro`, err: errors.New("connection reset by peer")}, bigLimit)

			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Equal(t, "request.malformed", problemBody(t, rec)["code"])
		})
	}
}
