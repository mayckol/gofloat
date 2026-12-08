package handlers

import (
	"bytes"
	"cmp"
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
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

// RequestBody is a request type that Decode fills and checks. Schema declares the Zog rules for its fields.
// Tag every field with the same name for both packages, `json:"capacity_tonnes" zog:"capacity_tonnes"`,
// so that the field of an error is the name the client sent and never the Go field name.
type RequestBody interface {
	Schema() *z.StructSchema
}

var (
	errSecondValue    = errors.New("the body holds more than one JSON value")
	errExpectedObject = errors.New("the body must begin with a JSON object")
)

// Decode reads the JSON body of r into dst, then checks dst against its schema.
// Malformed JSON, an empty body, a second value, an unknown field and a wrong top-level type give a 400.
// A body over the limit gives a 413. A field of the wrong JSON type or a broken schema rule gives a 422
// with one {field, message} per invalid field, and no message holds the rejected value.
// A body read cut by the read deadline is returned as is, for Handle to answer 503.
// Only the first problem of the decoder is reported, and the schema is not run on a body that failed to decode.
func Decode(r *http.Request, dst RequestBody) error {
	return decode(r.Body, dst, false)
}

// DecodeObject applies Decode's body and field rules and requires a top-level JSON object.
// A literal null body or a field whose name does not match exactly gives a 400 before field validation.
func DecodeObject(r *http.Request, dst RequestBody) error {
	return decode(r.Body, dst, true)
}

func decode(body io.Reader, dst RequestBody, requireObject bool) error {
	if err := readJSON(body, dst, requireObject); err != nil {
		return decodeError(err)
	}
	return validate(dst)
}

func readJSON(body io.Reader, dst any, requireObject bool) error {
	dec := json.NewDecoder(body)
	if requireObject {
		return readJSONObject(dec, dst)
	}
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return readJSONEnd(dec)
}

func readJSONObject(dec *json.Decoder, dst any) error {
	// Read the complete first value through the capped body before checking its type.
	var value json.RawMessage
	if err := dec.Decode(&value); err != nil {
		return err
	}
	if bytes.Equal(value, []byte("null")) {
		if err := readJSONEnd(dec); err != nil {
			return err
		}
		return errExpectedObject
	}
	if value[0] != '{' {
		return errExpectedObject
	}

	// Keep the existing field decoding and error semantics while matching names exactly.
	if err := jsonv2.Unmarshal(value, dst, json.DefaultOptionsV1(), jsonv2.MatchCaseInsensitiveNames(false), jsonv2.RejectUnknownMembers(true)); err != nil {
		return err
	}
	return readJSONEnd(dec)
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
	case errors.Is(err, errExpectedObject):
		return malformed(err, "The request body must be an object.")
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

func validate(dst RequestBody) error {
	issues := dst.Schema().Validate(dst)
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
	return &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The request body has invalid fields.", Fields: fields}
}
