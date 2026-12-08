package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// LogisticsSites serves the catalog over HTTP.
type LogisticsSites struct {
	Service *service.LogisticsSites
}

type logisticsSiteResponse struct {
	Code          string                   `json:"code"`
	Unlocode      *string                  `json:"unlocode"`
	Name          string                   `json:"name"`
	Kind          entity.LogisticsSiteKind `json:"kind"`
	Latitude      float64                  `json:"latitude"`
	Longitude     float64                  `json:"longitude"`
	OwnerClientID *uuid.UUID               `json:"owner_client_id"`
	Version       int32                    `json:"version"`
	CreatedAt     time.Time                `json:"created_at"`
	UpdatedAt     time.Time                `json:"updated_at"`
	CreatedBy     uuid.UUID                `json:"created_by"`
	UpdatedBy     uuid.UUID                `json:"updated_by"`
	DeactivatedAt *time.Time               `json:"deactivated_at"`
	DeactivatedBy *uuid.UUID               `json:"deactivated_by"`
}

type logisticsSitePageResponse struct {
	Data       []logisticsSiteResponse `json:"data"`
	NextCursor *string                 `json:"next_cursor"`
}

// Keep the raw editable fields so omitted PATCH fields, nulls and numeric precision survive decoding.
type logisticsSiteFields struct {
	Name      json.RawMessage `json:"name"`
	Kind      json.RawMessage `json:"kind"`
	Latitude  json.RawMessage `json:"latitude"`
	Longitude json.RawMessage `json:"longitude"`
}

// Field conversion checks presence and JSON types. The service validates domain values.
func (logisticsSiteFields) Schema() *z.StructSchema {
	return z.Struct(z.Shape{})
}

type createLogisticsSiteBody struct {
	logisticsSiteFields
	Code          json.RawMessage `json:"code"`
	Unlocode      *string         `json:"unlocode"`
	OwnerClientID *string         `json:"owner_client_id"`
}

func (b logisticsSiteFields) patch(required bool, fields *[]apperr.FieldError) entity.LogisticsSitePatch {
	return entity.LogisticsSitePatch{
		Name:      logisticsSiteField[string](b.Name, "name", "a string", required, fields),
		Kind:      logisticsSiteField[entity.LogisticsSiteKind](b.Kind, "kind", "a string", required, fields),
		Latitude:  logisticsSiteCoordinate(b.Latitude, "latitude", required, fields),
		Longitude: logisticsSiteCoordinate(b.Longitude, "longitude", required, fields),
	}
}

func logisticsSiteField[T any](raw json.RawMessage, name, jsonType string, required bool, fields *[]apperr.FieldError) *T {
	if len(raw) == 0 && !required {
		return nil
	}
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		*fields = append(*fields, apperr.FieldError{Field: name, Message: "must be " + jsonType})
		return nil
	}
	return value
}

func logisticsSiteCoordinate(raw json.RawMessage, name string, required bool, fields *[]apperr.FieldError) *float64 {
	value := logisticsSiteField[float64](raw, name, "a number", required, fields)
	if value != nil && !hasCoordinatePrecision(string(raw)) {
		*fields = append(*fields, apperr.FieldError{Field: name, Message: "must have at most six decimal places"})
	}
	return value
}

// Count decimal places before float64 conversion can round off nonzero digits.
func hasCoordinatePrecision(number string) bool {
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(number), "e")
	_, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimPrefix(strings.ReplaceAll(mantissa, ".", ""), "-")
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return true
	}
	var shift int64
	if hasExponent {
		var err error
		shift, err = strconv.ParseInt(exponent, 10, 32)
		if err != nil {
			return false
		}
	}
	decimalPlaces := len(fraction) - (len(digits) - len(significant))
	return int64(decimalPlaces)-shift <= 6
}

func (b createLogisticsSiteBody) site() (entity.NewLogisticsSite, error) {
	var fields []apperr.FieldError
	patch := b.patch(true, &fields)
	code := logisticsSiteField[string](b.Code, "code", "a string", true, &fields)
	var owner *uuid.UUID
	if b.OwnerClientID != nil {
		id, err := uuid.Parse(*b.OwnerClientID)
		if err != nil {
			fields = append(fields, apperr.FieldError{Field: "owner_client_id", Message: "must be a UUID"})
		} else {
			owner = &id
		}
	}
	if len(fields) != 0 {
		return entity.NewLogisticsSite{}, validationError(fields...)
	}
	return entity.NewLogisticsSite{
		Code: *code, Unlocode: b.Unlocode, Name: *patch.Name, Kind: *patch.Kind,
		Latitude: *patch.Latitude, Longitude: *patch.Longitude, OwnerClientID: owner,
	}, nil
}

func (h LogisticsSites) List(w http.ResponseWriter, r *http.Request) error {
	query, err := logisticsSiteQuery(r)
	if err != nil {
		return err
	}
	opts, err := logisticsSiteListOptions(query)
	if err != nil {
		return err
	}
	principal, _ := entity.PrincipalFrom(r.Context())
	page, err := h.Service.List(r.Context(), principal, opts)
	if err != nil {
		return err
	}
	data := make([]logisticsSiteResponse, 0, len(page.Data))
	for _, site := range page.Data {
		data = append(data, logisticsSiteResponse(site))
	}
	return JSON(w, http.StatusOK, logisticsSitePageResponse{Data: data, NextCursor: page.NextCursor}, JSONOptions{})
}

func (h LogisticsSites) Get(w http.ResponseWriter, r *http.Request) error {
	query, err := logisticsSiteQuery(r)
	if err != nil {
		return err
	}
	inactive, err := includeInactive(query)
	if err != nil {
		return err
	}
	principal, _ := entity.PrincipalFrom(r.Context())
	site, err := h.Service.Get(r.Context(), principal, chi.URLParam(r, "code"), inactive)
	return logisticsSiteResult(w, site, err)
}

func logisticsSiteQuery(r *http.Request) (url.Values, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, invalidLogisticsSiteQuery("query", "must be a valid query string")
	}
	return query, nil
}

func includeInactive(query url.Values) (bool, error) {
	values, supplied := query["include_inactive"]
	if !supplied {
		return false, nil
	}
	if len(values) == 1 {
		if inactive, valid := map[string]bool{"true": true, "false": false}[values[0]]; valid {
			return inactive, nil
		}
	}
	return false, invalidLogisticsSiteQuery("include_inactive", "must be true or false")
}

func logisticsSiteListOptions(query url.Values) (service.LogisticsSiteListOptions, error) {
	inactive, err := includeInactive(query)
	if err != nil {
		return service.LogisticsSiteListOptions{}, err
	}
	for _, name := range []string{"kind", "cursor", "limit"} {
		if values, supplied := query[name]; supplied && (len(values) != 1 || values[0] == "") {
			return service.LogisticsSiteListOptions{}, invalidLogisticsSiteQuery(name, "must have a single nonempty value")
		}
	}
	opts := service.LogisticsSiteListOptions{
		Kind: entity.LogisticsSiteKind(query.Get("kind")), IncludeInactive: inactive, Cursor: query.Get("cursor"),
	}
	if limit := query.Get("limit"); limit != "" {
		opts.Limit, err = strconv.Atoi(limit)
		if err != nil || opts.Limit == 0 {
			return service.LogisticsSiteListOptions{}, invalidLogisticsSiteQuery("limit", "must be an integer between 1 and 100")
		}
	}
	return opts, nil
}

func invalidLogisticsSiteQuery(field, message string) error {
	return &apperr.Error{
		Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The query has invalid fields.",
		Fields: []apperr.FieldError{{Field: field, Message: message}},
	}
}

func (h LogisticsSites) Create(w http.ResponseWriter, r *http.Request) error {
	var body createLogisticsSiteBody
	if err := DecodeObject(r, &body); err != nil {
		return err
	}
	input, err := body.site()
	if err != nil {
		return err
	}
	principal, _ := entity.PrincipalFrom(r.Context())
	site, err := h.Service.Create(r.Context(), principal, input)
	if err != nil {
		return err
	}
	return JSON(w, http.StatusCreated, logisticsSiteResponse(site), JSONOptions{
		Version: int64(site.Version), Location: "/api/v1/logistics-sites/" + site.Code,
	})
}

func (h LogisticsSites) Patch(w http.ResponseWriter, r *http.Request) error {
	var body logisticsSiteFields
	if err := DecodeObject(r, &body); err != nil {
		return err
	}
	var fields []apperr.FieldError
	patch := body.patch(false, &fields)
	if len(fields) != 0 {
		return validationError(fields...)
	}
	version, err := logisticsSiteVersion(r)
	if err != nil {
		return err
	}
	principal, _ := entity.PrincipalFrom(r.Context())
	site, err := h.Service.Patch(r.Context(), principal, chi.URLParam(r, "code"), version, patch)
	return logisticsSiteResult(w, site, err)
}

func (h LogisticsSites) Deactivate(w http.ResponseWriter, r *http.Request) error {
	return logisticsSiteTransition(w, r, h.Service.Deactivate)
}

func (h LogisticsSites) Reactivate(w http.ResponseWriter, r *http.Request) error {
	return logisticsSiteTransition(w, r, h.Service.Reactivate)
}

func logisticsSiteTransition(w http.ResponseWriter, r *http.Request, change func(context.Context, entity.Principal, string, int32) (entity.LogisticsSite, error)) error {
	version, err := logisticsSiteVersion(r)
	if err != nil {
		return err
	}
	principal, _ := entity.PrincipalFrom(r.Context())
	site, err := change(r.Context(), principal, chi.URLParam(r, "code"), version)
	return logisticsSiteResult(w, site, err)
}

func logisticsSiteVersion(r *http.Request) (int32, error) {
	values := r.Header.Values("If-Match")
	if len(values) == 0 {
		return 0, &HTTPError{Status: http.StatusPreconditionRequired, Code: "precondition.required", Detail: "The If-Match header is required."}
	}
	tag := values[0]
	if len(values) != 1 || len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return 0, apperr.ErrPreconditionFailed
	}
	version, err := strconv.ParseInt(tag[1:len(tag)-1], 10, 32)
	if err != nil || version < 1 || strconv.FormatInt(version, 10) != tag[1:len(tag)-1] {
		return 0, apperr.ErrPreconditionFailed
	}
	return int32(version), nil
}

func logisticsSiteResult(w http.ResponseWriter, site entity.LogisticsSite, err error) error {
	if err != nil {
		return err
	}
	return JSON(w, http.StatusOK, logisticsSiteResponse(site), JSONOptions{Version: int64(site.Version)})
}
