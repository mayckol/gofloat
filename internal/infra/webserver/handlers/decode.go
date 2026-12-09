package handlers

import (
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

	"github.com/mayckol/gofloat/pkg/apperr"
)

var (
	errSecondValue    = errors.New("the body holds more than one JSON value")
	errExpectedObject = errors.New("the body must begin with a JSON object")
)

// Decode reads the JSON body of r into dst.
// Malformed JSON, an empty body, a second value, an unknown field and a wrong top-level type give a 400.
// A body over the limit gives a 413. A field of the wrong JSON type gives a 422.
// A body read cut by the read deadline is returned as is, for Handle to answer 503.
func Decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if err := readJSONEnd(dec); err != nil {
		return decodeError(err)
	}
	return nil
}

// DecodeObject reads exactly one object with the given JSON field names.
// Numbers retain their original precision for field validation.
func DecodeObject(r *http.Request, allowedFields ...string) (map[string]any, error) {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, decodeError(err)
	}
	if err := readJSONEnd(dec); err != nil {
		return nil, decodeError(err)
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, malformed(errExpectedObject, "The request body must be an object.")
	}
	for field := range object {
		if !slices.Contains(allowedFields, field) {
			return nil, malformed(nil, fmt.Sprintf("Unknown field %q.", field))
		}
	}
	return object, nil
}

func readJSONEnd(dec *json.Decoder) error {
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
	return invalidBodyFields(apperr.FieldError{Field: e.Field, Message: message})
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

// ValidationError turns schema issues into the API's field-validation problem.
func ValidationError(issues z.ZogIssueList) error {
	if len(issues) == 0 {
		return nil
	}
	fields := make([]apperr.FieldError, 0, len(issues))
	for _, issue := range issues {
		fields = append(fields, apperr.FieldError{Field: issue.PathString(), Message: issue.Message})
	}
	// Zog walks its shape in map order, so the same body would list its fields in a different order each time.
	slices.SortFunc(fields, func(a, b apperr.FieldError) int { return strings.Compare(a.Field, b.Field) })
	return invalidBodyFields(fields...)
}

func invalidBodyFields(fields ...apperr.FieldError) error {
	return &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The request body has invalid fields.", Fields: fields}
}
