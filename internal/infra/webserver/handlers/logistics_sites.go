package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	z "github.com/Oudwins/zog"
	"github.com/Oudwins/zog/conf"
	"github.com/Oudwins/zog/zconst"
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

type createLogisticsSiteBody struct {
	Code          string
	Name          string
	Kind          entity.LogisticsSiteKind
	Latitude      float64
	Longitude     float64
	Unlocode      *string
	OwnerClientID *string `zog:"owner_client_id"`
}

var (
	unlocodePattern   = regexp.MustCompile(`^[A-Z]{2}[A-Z2-9]{3}$`)
	logisticsSiteName = logisticsSiteJSONString(z.String().TestFunc(func(name *string, _ z.Ctx) bool {
		return validLogisticsSiteName(*name)
	}, z.Message("must be nonblank text of at most 200 characters")))
	logisticsSiteKind = logisticsSiteJSONString(z.StringLike[entity.LogisticsSiteKind]().TestFunc(
		func(kind *entity.LogisticsSiteKind, _ z.Ctx) bool { return kind.Valid() },
		z.Message(entity.LogisticsSiteKindMessage),
	))
	logisticsSiteLatitude  = logisticsSiteCoordinateSchema(90)
	logisticsSiteLongitude = logisticsSiteCoordinateSchema(180)

	createLogisticsSiteSchema = z.Struct(z.Shape{
		"code": logisticsSiteJSONString(z.String().TestFunc(func(code *string, _ z.Ctx) bool {
			return entity.ValidLogisticsSiteCode(*code)
		}, z.Message("must be 3 to 16 uppercase letters, digits or hyphens and begin with a letter or digit"))),
		"name":      logisticsSiteName,
		"kind":      logisticsSiteKind,
		"latitude":  logisticsSiteLatitude,
		"longitude": logisticsSiteLongitude,
		"unlocode":  z.Ptr(logisticsSiteJSONString(z.String().Match(unlocodePattern, z.Message("must be a valid UN/LOCODE")))),
		"OwnerClientID": z.Ptr(logisticsSiteJSONString(z.String().TestFunc(func(value *string, _ z.Ctx) bool {
			_, err := uuid.Parse(*value)
			return err == nil
		}, z.Message("must be a UUID")))),
	}).TestFunc(func(value any, _ z.Ctx) bool {
		body := value.(*createLogisticsSiteBody)
		return body.OwnerClientID != nil || !entity.ValidLogisticsSiteCode(body.Code) || unlocodePattern.MatchString(body.Code)
	}, z.IssuePath([]string{"code"}), z.Message("must be a valid UN/LOCODE for a public site")).
		TestFunc(func(value any, _ z.Ctx) bool {
			body := value.(*createLogisticsSiteBody)
			if body.OwnerClientID != nil || body.Unlocode == nil || body.Code == "" {
				return true
			}
			return !unlocodePattern.MatchString(*body.Unlocode) || *body.Unlocode == body.Code
		}, z.IssuePath([]string{"unlocode"}), z.Message("must match the code for a public site"))
	patchLogisticsSiteSchema = z.Struct(z.Shape{
		"name":      z.Ptr(logisticsSiteName),
		"kind":      z.Ptr(logisticsSiteKind),
		"latitude":  z.Ptr(logisticsSiteLatitude),
		"longitude": z.Ptr(logisticsSiteLongitude),
	})
	logisticsSiteBodyIssues = z.WithIssueFormatter(func(issue *z.ZogIssue, ctx z.Ctx) {
		if issue.Dtype == zconst.TypeString && issue.Code == zconst.IssueCodeCoerce {
			issue.SetMessage("must be a string")
			return
		}
		conf.IssueFormatter(issue, ctx)
	})
)

func logisticsSiteCoordinateSchema(max float64) z.ZogSchema {
	return z.Preprocess(parseLogisticsSiteCoordinate, z.Float64().TestFunc(func(coordinate *float64, _ z.Ctx) bool {
		return math.Abs(*coordinate) <= max
	}, z.Message(fmt.Sprintf("must be between %g and %g with at most six decimal places", -max, max))))
}

func logisticsSiteJSONString(schema z.ZogSchema) z.ZogSchema {
	// Zog's typed preprocessor enforces the JSON type before the string schema can coerce it.
	return z.Preprocess(func(value string, _ z.Ctx) (string, error) {
		return value, nil
	}, schema)
}

func parseLogisticsSiteCoordinate(value any, ctx z.Ctx) (float64, error) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, ctx.Issue().SetMessage("must be a number")
	}
	if !hasCoordinatePrecision(number.String()) {
		return 0, ctx.Issue().SetMessage("must have at most six decimal places")
	}
	coordinate, err := number.Float64()
	if err != nil {
		return 0, ctx.Issue().SetMessage("must be a finite number")
	}
	return coordinate, nil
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

func (b createLogisticsSiteBody) site() entity.NewLogisticsSite {
	var owner *uuid.UUID
	if b.OwnerClientID != nil {
		id := uuid.MustParse(*b.OwnerClientID)
		owner = &id
	}
	return entity.NewLogisticsSite{
		Code: b.Code, Unlocode: b.Unlocode, Name: b.Name, Kind: b.Kind,
		Latitude: b.Latitude, Longitude: b.Longitude, OwnerClientID: owner,
	}
}

func validLogisticsSiteName(name string) bool {
	return utf8.RuneCountInString(name) <= 200 && strings.TrimSpace(name) != "" && !strings.ContainsRune(name, 0)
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
	return logisticsSiteListFilters(query, inactive)
}

func logisticsSiteListFilters(query url.Values, includeInactive bool) (service.LogisticsSiteListOptions, error) {
	var limit int
	if value := query.Get("limit"); value != "" {
		var err error
		limit, err = strconv.Atoi(value)
		if err != nil || limit == 0 {
			message := fmt.Sprintf("must be an integer between 1 and %d", service.MaxLogisticsSitePageSize)
			return service.LogisticsSiteListOptions{}, invalidLogisticsSiteQuery("limit", message)
		}
	}
	var fields []apperr.FieldError
	if limit < 0 || limit > service.MaxLogisticsSitePageSize {
		message := fmt.Sprintf("must be between 1 and %d", service.MaxLogisticsSitePageSize)
		fields = append(fields, apperr.FieldError{Field: "limit", Message: message})
	}
	kind := entity.LogisticsSiteKind(query.Get("kind"))
	if kind != "" && !kind.Valid() {
		fields = append(fields, apperr.FieldError{Field: "kind", Message: entity.LogisticsSiteKindMessage})
	}
	afterCode, valid := logisticsSiteCursor(query.Get("cursor"))
	if !valid {
		fields = append(fields, apperr.FieldError{Field: "cursor", Message: "must be a valid catalog cursor"})
	}
	if len(fields) != 0 {
		return service.LogisticsSiteListOptions{}, &apperr.Error{
			Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "One or more fields are invalid.", Fields: fields,
		}
	}
	return service.LogisticsSiteListOptions{
		Kind: kind, IncludeInactive: includeInactive, AfterCode: afterCode, Limit: limit,
	}, nil
}

func logisticsSiteCursor(cursor string) (string, bool) {
	if cursor == "" {
		return "", true
	}
	code, err := base64.RawURLEncoding.DecodeString(cursor)
	return string(code), err == nil && entity.ValidLogisticsSiteCode(string(code)) &&
		base64.RawURLEncoding.EncodeToString(code) == cursor
}

func invalidLogisticsSiteQuery(field, message string) error {
	return &apperr.Error{
		Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The query has invalid fields.",
		Fields: []apperr.FieldError{{Field: field, Message: message}},
	}
}

func (h LogisticsSites) Create(w http.ResponseWriter, r *http.Request) error {
	fields, err := DecodeObject(r, "code", "name", "kind", "latitude", "longitude", "unlocode", "owner_client_id")
	if err != nil {
		return err
	}
	var body createLogisticsSiteBody
	if err := ValidationError(createLogisticsSiteSchema.Parse(fields, &body, logisticsSiteBodyIssues)); err != nil {
		return err
	}
	principal, _ := entity.PrincipalFrom(r.Context())
	site, err := h.Service.Create(r.Context(), principal, body.site())
	if err != nil {
		return err
	}
	return JSON(w, http.StatusCreated, logisticsSiteResponse(site), JSONOptions{
		Version: int64(site.Version), Location: "/api/v1/logistics-sites/" + site.Code,
	})
}

func (h LogisticsSites) Patch(w http.ResponseWriter, r *http.Request) error {
	fields, err := DecodeObject(r, "name", "kind", "latitude", "longitude")
	if err != nil {
		return err
	}
	// Zog's optional pointers treat nil as absent. Keep explicit JSON nulls present
	// so the field schema rejects them, while omitted fields leave the patch untouched.
	for name, value := range fields {
		if value == nil {
			fields[name] = struct{}{}
		}
	}
	var patch entity.LogisticsSitePatch
	if err := ValidationError(patchLogisticsSiteSchema.Parse(fields, &patch, logisticsSiteBodyIssues)); err != nil {
		return err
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
