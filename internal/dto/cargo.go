package dto

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// cargoNumber keeps the decimal token until its precision has been validated.
type cargoNumber string

func (n *cargoNumber) UnmarshalJSON(raw []byte) error {
	*n = cargoNumber(raw)
	return nil
}

func (n cargoNumber) float64() float64 {
	value, _ := strconv.ParseFloat(string(n), 64)
	return value
}

func (n cargoNumber) float64Ptr() *float64 {
	value := n.float64()
	return &value
}

func cargoNumberRule(decimals int, minimum, maximum float64, message string) *z.Custom[cargoNumber] {
	return z.CustomFunc(func(n *cargoNumber, _ z.Ctx) bool {
		mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(string(*n)), "e")
		shift := int64(0)
		if hasExponent {
			parsed, err := strconv.ParseInt(exponent, 10, 32)
			if err != nil {
				return false
			}
			shift = parsed
		}
		_, fraction, _ := strings.Cut(mantissa, ".")
		value, err := strconv.ParseFloat(string(*n), 64)
		return err == nil && int64(len(fraction))-shift <= int64(decimals) && value >= minimum && value <= maximum
	}, z.Message(message))
}

// cargoLocationIn uses the shared location shape with exact decimal input for coordinates.
type cargoLocationIn struct {
	Latitude     *cargoNumber `json:"latitude" zog:"latitude"`
	Longitude    *cargoNumber `json:"longitude" zog:"longitude"`
	FacilityCode *string      `json:"facility_code" zog:"facility_code"`
	nullFields   []string
}

func (in *cargoLocationIn) UnmarshalJSON(raw []byte) error {
	type location cargoLocationIn
	var err error
	in.nullFields, err = decodeCargoFields(raw, (*location)(in))
	return err
}

func (in cargoLocationIn) Location() entity.Location {
	l := entity.Location{FacilityCode: in.FacilityCode}
	if in.Latitude != nil {
		l.Latitude = in.Latitude.float64Ptr()
	}
	if in.Longitude != nil {
		l.Longitude = in.Longitude.float64Ptr()
	}
	return l
}

func cargoLocationSchema() *z.StructSchema {
	return locationSchema().Extend(z.Shape{
		"Latitude": z.Ptr(cargoNumberRule(coordinateDecimals, -90, 90,
			"must be between -90 and 90 with at most 6 decimals")),
		"Longitude": z.Ptr(cargoNumberRule(coordinateDecimals, -180, 180,
			"must be between -180 and 180 with at most 6 decimals")),
	}).TestFunc(func(value any, _ z.Ctx) bool {
		in, ok := value.(*cargoLocationIn)
		return !ok || len(in.nullFields) == 0
	}, z.Message("must not contain null properties"))
}

func cargoDescriptionRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).TestFunc(func(description *string, _ z.Ctx) bool {
		length := utf8.RuneCountInString(strings.TrimSpace(*description))
		return length >= 1 && length <= 500
	}, z.Message("must be 1 to 500 characters, excluding surrounding whitespace"))
}

func cargoWeightRule() *z.Custom[cargoNumber] {
	return cargoNumberRule(3, 0.001, 999_999_999.999,
		"must be positive, at most 999999999.999, with at most 3 decimals")
}

// CargoIDIn is the path parameter for a booking.
type CargoIDIn struct {
	ID string `zog:"id"`
}

func (in *CargoIDIn) Schema() *z.StructSchema { return vesselIDSchema }

func (in *CargoIDIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	return httpx.Validate(in)
}

func (in CargoIDIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// CreateCargoIn is the request for a new booking.
type CreateCargoIn struct {
	Description  string           `json:"description" zog:"description"`
	WeightTonnes *cargoNumber     `json:"weight_tonnes" zog:"weight_tonnes"`
	VesselID     string           `json:"vessel_id" zog:"vessel_id"`
	Origin       *cargoLocationIn `json:"origin" zog:"origin"`
	Destination  *cargoLocationIn `json:"destination" zog:"destination"`
}

var createCargoSchema = z.Struct(z.Shape{
	"Description":  cargoDescriptionRule(),
	"WeightTonnes": z.Ptr(cargoWeightRule()).NotNil(z.Message("is required")),
	"VesselID":     vesselIDRule(),
	"Origin":       z.Ptr(cargoLocationSchema()).NotNil(z.Message("is required")),
	"Destination":  z.Ptr(cargoLocationSchema()).NotNil(z.Message("is required")),
})

func (in *CreateCargoIn) Schema() *z.StructSchema { return createCargoSchema }

func (in *CreateCargoIn) Parse(r *http.Request) error { return httpx.DecodeObject(r, in) }

// Booking returns validated input for the booking service.
func (in CreateCargoIn) Booking() service.CargoBooking {
	return service.CargoBooking{
		Description: strings.TrimSpace(in.Description), WeightTonnes: in.WeightTonnes.float64(),
		VesselID: uuid.MustParse(in.VesselID), Origin: in.Origin.Location(), Destination: in.Destination.Location(),
	}
}

// EditCargoIn is the conditional PATCH request. Its fields replace the corresponding values when supplied.
type EditCargoIn struct {
	ID           string           `json:"-" zog:"id"`
	Version      int64            `json:"-"`
	Description  *string          `json:"description" zog:"description"`
	WeightTonnes *cargoNumber     `json:"weight_tonnes" zog:"weight_tonnes"`
	VesselID     *string          `json:"vessel_id" zog:"vessel_id"`
	Origin       *cargoLocationIn `json:"origin" zog:"origin"`
	Destination  *cargoLocationIn `json:"destination" zog:"destination"`
	nullFields   []string
}

var editCargoSchema = z.Struct(z.Shape{
	"ID":           vesselIDRule(),
	"Description":  z.Ptr(cargoDescriptionRule()),
	"WeightTonnes": z.Ptr(cargoWeightRule()),
	"VesselID":     z.Ptr(vesselIDRule()),
	"Origin":       z.Ptr(cargoLocationSchema()),
	"Destination":  z.Ptr(cargoLocationSchema()),
})

func (in *EditCargoIn) Schema() *z.StructSchema { return editCargoSchema }

// UnmarshalJSON distinguishes omitted fields from explicit nulls in the patch.
func (in *EditCargoIn) UnmarshalJSON(raw []byte) error {
	type patch EditCargoIn
	var err error
	in.nullFields, err = decodeCargoFields(raw, (*patch)(in))
	return err
}

func decodeCargoFields(raw []byte, dst any) ([]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var nullFields []string
	for field, value := range fields {
		if string(value) == "null" {
			nullFields = append(nullFields, strings.ToLower(field))
		}
	}
	return nullFields, nil
}

func (in *EditCargoIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := httpx.DecodeObject(r, in); err != nil {
		return err
	}
	if len(in.nullFields) > 0 {
		slices.Sort(in.nullFields)
		fields := make([]apperr.FieldError, 0, len(in.nullFields))
		for _, field := range in.nullFields {
			fields = append(fields, apperr.FieldError{Field: field, Message: "must not be null"})
		}
		return &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "The request has invalid fields.", Fields: fields}
	}
	var err error
	in.Version, err = httpx.IfMatch(r)
	return err
}

func (in EditCargoIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// Changes returns validated, normalized edits.
func (in EditCargoIn) Changes() service.CargoChanges {
	var changes service.CargoChanges
	if in.Description != nil {
		description := strings.TrimSpace(*in.Description)
		changes.Description = &description
	}
	if in.WeightTonnes != nil {
		changes.WeightTonnes = in.WeightTonnes.float64Ptr()
	}
	if in.VesselID != nil {
		id := uuid.MustParse(*in.VesselID)
		changes.VesselID = &id
	}
	if in.Origin != nil {
		origin := in.Origin.Location()
		changes.Origin = &origin
	}
	if in.Destination != nil {
		destination := in.Destination.Location()
		changes.Destination = &destination
	}
	return changes
}

// CancelCargoIn accepts a path and an If-Match header, with no fields in the body.
type CancelCargoIn struct {
	ID      string `json:"-" zog:"id"`
	Version int64  `json:"-"`
}

func (in *CancelCargoIn) Schema() *z.StructSchema { return vesselIDSchema }

func (in *CancelCargoIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := httpx.DecodeOptionalObject(r, in); err != nil {
		return err
	}
	var err error
	in.Version, err = httpx.IfMatch(r)
	return err
}

func (in CancelCargoIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// ListCargoesIn is the filtered, cursor-based browse request.
type ListCargoesIn struct {
	Limit    int    `zog:"limit"`
	Cursor   string `zog:"cursor"`
	Status   string `zog:"status"`
	VesselID string `zog:"vessel_id"`
}

var listCargoesSchema = z.Struct(z.Shape{
	"Limit": z.Int().Default(20).GTE(1, z.Message("must be at least 1")).LTE(100, z.Message("must be at most 100")),
	"Cursor": z.String().TestFunc(func(cursor *string, _ z.Ctx) bool {
		_, _, ok := vesselKeyOfCursor(*cursor)
		return ok
	}, z.Message("is not a cursor this API returned")),
	"Status": z.String().OneOf([]string{
		string(entity.CargoStatusPending), string(entity.CargoStatusInTransit),
		string(entity.CargoStatusDelivered), string(entity.CargoStatusCancelled),
	}, z.Message("must be a cargo status")),
	"VesselID": z.String().UUID(z.Message("must be a UUID")),
})

func (in *ListCargoesIn) Schema() *z.StructSchema { return listCargoesSchema }

func (in *ListCargoesIn) Parse(r *http.Request) error { return httpx.ParseQuery(r, in) }

func (in ListCargoesIn) Query() database.CargoQuery {
	at, id, _ := vesselKeyOfCursor(in.Cursor)
	q := database.CargoQuery{AfterCreatedAt: at, AfterID: id, Limit: in.Limit, Status: entity.CargoStatus(in.Status)}
	if in.VesselID != "" {
		vesselID := uuid.MustParse(in.VesselID)
		q.VesselID = &vesselID
	}
	return q
}

type cargoBody struct {
	ID            uuid.UUID          `json:"id"`
	Description   string             `json:"description"`
	WeightTonnes  float64            `json:"weight_tonnes"`
	VesselID      uuid.UUID          `json:"vessel_id"`
	Status        entity.CargoStatus `json:"status"`
	Origin        LocationOut        `json:"origin"`
	Destination   LocationOut        `json:"destination"`
	OwnerClientID uuid.UUID          `json:"owner_client_id"`
	Version       int64              `json:"version"`
	CreatedAt     time.Time          `json:"created_at"`
	CreatedBy     uuid.UUID          `json:"created_by"`
	UpdatedAt     time.Time          `json:"updated_at"`
	UpdatedBy     uuid.UUID          `json:"updated_by"`
}

func cargoBodyOf(c entity.Cargo) cargoBody {
	return cargoBody{
		ID: c.ID, Description: c.Description, WeightTonnes: c.WeightTonnes, VesselID: c.VesselID, Status: c.Status,
		Origin: locationOut(c.Origin), Destination: locationOut(c.Destination), OwnerClientID: c.OwnerClientID,
		Version: c.Version, CreatedAt: c.CreatedAt.UTC(), CreatedBy: c.CreatedBy, UpdatedAt: c.UpdatedAt.UTC(), UpdatedBy: c.UpdatedBy,
	}
}

// CargoOut is a single booking with its ETag and, on create, its Location.
type CargoOut struct {
	status   int
	location string
	body     cargoBody
}

func CargoFound(c entity.Cargo) CargoOut {
	return CargoOut{status: http.StatusOK, body: cargoBodyOf(c)}
}

func CargoCreated(c entity.Cargo) CargoOut {
	return CargoOut{status: http.StatusCreated, location: "/api/v1/cargoes/" + c.ID.String(), body: cargoBodyOf(c)}
}

func (o CargoOut) Send(w http.ResponseWriter) error {
	return httpx.JSON(w, o.status, o.body, httpx.JSONOptions{Version: o.body.Version, Location: o.location})
}

// CargoListOut is a visible page of bookings.
type CargoListOut struct {
	Data       []cargoBody `json:"data"`
	NextCursor *string     `json:"next_cursor"`
}

func CargoList(page service.CargoPage) CargoListOut {
	out := CargoListOut{Data: make([]cargoBody, 0, len(page.Cargoes))}
	for _, c := range page.Cargoes {
		out.Data = append(out.Data, cargoBodyOf(c))
	}
	if page.More {
		last := out.Data[len(out.Data)-1]
		cursor := base64.RawURLEncoding.EncodeToString([]byte(last.CreatedAt.Format(time.RFC3339Nano) + "_" + last.ID.String()))
		out.NextCursor = &cursor
	}
	return out
}

func (o CargoListOut) Send(w http.ResponseWriter) error {
	return httpx.JSON(w, http.StatusOK, o, httpx.JSONOptions{})
}
