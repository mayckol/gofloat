package httpx

import (
	"bufio"
	"cmp"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"

	z "github.com/Oudwins/zog"
	"github.com/Oudwins/zog/zhttp"

	"github.com/mayckol/gofloat/pkg/apperr"
)

// RequestBody is a request type that Decode fills and checks. Schema declares the Zog rules for its fields.
// Tag every field with the same name for both packages, `json:"capacity_tonnes" zog:"capacity_tonnes"`,
// so that the field of an error is the name the client sent and never the Go field name.
type RequestBody interface {
	Schema() *z.StructSchema
}

var errSecondValue = errors.New("the body holds more than one JSON value")

// Decode reads the JSON body of r into dst, then checks dst against its schema.
// Malformed JSON, an empty body, a second value, an unknown field and a wrong top-level type give a 400.
// A body over the limit gives a 413. A field of the wrong JSON type or a broken schema rule gives a 422
// with one {field, message} per invalid field, and no message holds the rejected value.
// A body read cut by the read deadline is returned as is, for Handle to answer 503.
// Only the first problem of the decoder is reported, and the schema is not run on a body that failed to decode.
func Decode(r *http.Request, dst RequestBody) error {
	if err := readJSON(r.Body, dst); err != nil {
		return decodeError(err)
	}
	return Validate(dst)
}

// DecodeObject reads a request object and rejects a top-level JSON null.
func DecodeObject(r *http.Request, dst RequestBody) error {
	return decodeObject(r.Body, dst)
}

// DecodeOptionalObject validates dst alone when the bounded request stream contains no bytes.
func DecodeOptionalObject(r *http.Request, dst RequestBody) error {
	if r.Body == nil {
		return Validate(dst)
	}
	body := bufio.NewReader(r.Body)
	_, err := body.Peek(1)
	if errors.Is(err, io.EOF) {
		return Validate(dst)
	}
	if err != nil {
		return decodeError(err)
	}
	return decodeObject(body, dst)
}

func decodeObject(body io.Reader, dst RequestBody) error {
	// Decoding through the interface preserves the prefilled DTO for an object
	// and clears the interface for null.
	if err := readJSON(body, &dst); err != nil {
		return decodeError(err)
	}
	if dst == nil {
		return malformed(nil, "The request body must be an object.")
	}
	return Validate(dst)
}

func readJSON(body io.Reader, dst any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	// A body cut at the size limit can finish its first value and fail only on the next read.
	_, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errSecondValue
	}
	return err
}

func decodeError(err error) error {
	var tooLarge *http.MaxBytesError
	var wrongType *json.UnmarshalTypeError
	switch {
	case errors.As(err, &tooLarge):
		return &HTTPError{Status: http.StatusRequestEntityTooLarge, Code: "request.too_large", Detail: "The request body is too large.", Err: err}
	case errors.Is(err, os.ErrDeadlineExceeded):
		return fmt.Errorf("read request body: %w", err)
	case errors.As(err, &wrongType):
		return wrongTypeError(wrongType)
	}
	return malformed(err, malformedDetail(err))
}

func malformed(err error, detail string) error {
	return &HTTPError{Status: http.StatusBadRequest, Code: "request.malformed", Detail: detail, Err: err}
}

// malformedDetail names an unknown field. encoding/json reports it as a plain error with no type to match.
func malformedDetail(err error) string {
	name, isUnknownField := strings.CutPrefix(err.Error(), "json: unknown field ")
	if isUnknownField {
		return "Unknown field " + name + "."
	}
	return "The request body is not valid JSON."
}

// wrongTypeError answers a value of the wrong JSON type. With no field, the whole body has the wrong type,
// and there is no field to name.
func wrongTypeError(e *json.UnmarshalTypeError) error {
	message := expectedType(e.Type)
	if e.Field == "" {
		return malformed(e, "The request body "+message+".")
	}
	return validationError(apperr.FieldError{Field: e.Field, Message: message})
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

// expectedTypes says what a JSON value must be for each kind of Go type.
var expectedTypes = map[reflect.Kind]string{
	reflect.Int:     "must be a whole number",
	reflect.Int8:    "must be a whole number",
	reflect.Int16:   "must be a whole number",
	reflect.Int32:   "must be a whole number",
	reflect.Int64:   "must be a whole number",
	reflect.Uint:    "must be a whole number",
	reflect.Uint8:   "must be a whole number",
	reflect.Uint16:  "must be a whole number",
	reflect.Uint32:  "must be a whole number",
	reflect.Uint64:  "must be a whole number",
	reflect.Float32: "must be a number",
	reflect.Float64: "must be a number",
	reflect.String:  "must be a string",
	reflect.Bool:    "must be true or false",
	reflect.Struct:  "must be an object",
	reflect.Map:     "must be an object",
	reflect.Slice:   "must be an array",
	reflect.Array:   "must be an array",
}

// expectedType never names the value that was sent. A type with its own text parser, such as a UUID, is sent as a string.
func expectedType(t reflect.Type) string {
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		return "must be a string"
	}
	return cmp.Or(expectedTypes[t.Kind()], "has the wrong type")
}

// Validate checks dst against its schema. Decode calls it after reading the body; call it alone for
// input read from the path. Every issue becomes one {field, message} of a 422, sorted by field, and
// no message holds the rejected value.
func Validate(dst RequestBody) error {
	return issuesError(dst.Schema().Validate(dst))
}

// ParseQuery fills dst from the query string of r, converting each value to its field's type, and
// checks it against its schema. Unknown parameters are ignored. Its 422 is the one Validate gives.
func ParseQuery(r *http.Request, dst RequestBody) error {
	return issuesError(dst.Schema().Parse(zhttp.Config.Parsers.Query(r), dst))
}

func issuesError(issues z.ZogIssueList) error {
	if len(issues) == 0 {
		return nil
	}
	fields := make([]apperr.FieldError, 0, len(issues))
	for _, issue := range issues {
		fields = append(fields, apperr.FieldError{Field: issue.PathString(), Message: issue.Message})
	}
	// Zog walks its shape in map order, so the same body would list its fields in a different order each time.
	slices.SortFunc(fields, func(a, b apperr.FieldError) int { return strings.Compare(a.Field, b.Field) })
	return validationError(fields...)
}

func validationError(fields ...apperr.FieldError) error {
	return &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The request has invalid fields.", Fields: fields}
}
