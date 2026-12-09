package dto

import (
	"net/http"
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
)

// weightRule is Required because Zog skips the rules of a zero number that is not: a weight of 0 must fail
// GT(0). numeric(12,3) in the database.
func weightRule() *z.NumberSchema[float64] {
	message := z.Message("must be positive, at most 999999999.999, with at most 3 decimals")
	return z.Float64().Required(message).GT(0, message).LTE(999_999_999.999, message).
		TestFunc(atMostDecimals(3), message)
}

func cargoDescriptionRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).TestFunc(func(description *string, _ z.Ctx) bool {
		length := utf8.RuneCountInString(strings.TrimSpace(*description))
		return length >= 1 && length <= 500
	}, z.Message("must be 1 to 500 characters, excluding surrounding whitespace"))
}

// CargoIDIn is the path parameter for a booking.
type CargoIDIn struct {
	ID string `zog:"id"`
}

func (in *CargoIDIn) Schema() *z.StructSchema { return idPathSchema }

func (in *CargoIDIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	return httpx.Validate(in)
}

func (in CargoIDIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// CreateCargoIn is the request for a new booking.
type CreateCargoIn struct {
	Description  string      `json:"description" zog:"description"`
	WeightTonnes *float64    `json:"weight_tonnes" zog:"weight_tonnes"`
	VesselID     string      `json:"vessel_id" zog:"vessel_id"`
	Origin       *LocationIn `json:"origin" zog:"origin"`
	Destination  *LocationIn `json:"destination" zog:"destination"`
	key          *entity.IdempotencyKey
}

var createCargoSchema = z.Struct(z.Shape{
	"Description":  cargoDescriptionRule(),
	"WeightTonnes": z.Ptr(weightRule()).NotNil(z.Message("is required")),
	"VesselID":     uuidRule(),
	"Origin":       z.Ptr(locationSchema()).NotNil(z.Message("is required")),
	"Destination":  z.Ptr(locationSchema()).NotNil(z.Message("is required")),
})

func (in *CreateCargoIn) Schema() *z.StructSchema { return createCargoSchema }

func (in *CreateCargoIn) Parse(r *http.Request) error {
	key, err := idempotencyKey(r)
	if err != nil {
		return err
	}
	in.key = key
	return httpx.Decode(r, in)
}

// Key is the optional Idempotency-Key of the booking (Q16), nil without one.
func (in *CreateCargoIn) Key() *entity.IdempotencyKey { return in.key }

// Booking returns validated input for the booking service.
func (in CreateCargoIn) Booking() service.CargoBooking {
	return service.CargoBooking{
		Description: strings.TrimSpace(in.Description), WeightTonnes: *in.WeightTonnes,
		VesselID: uuid.MustParse(in.VesselID), Origin: in.Origin.Location(), Destination: in.Destination.Location(),
	}
}

// EditCargoIn is the conditional PATCH request. A field that is sent replaces the stored value; a missing or
// null field keeps it.
type EditCargoIn struct {
	ID           string      `json:"-" zog:"id"`
	Version      int64       `json:"-"`
	Description  *string     `json:"description" zog:"description"`
	WeightTonnes *float64    `json:"weight_tonnes" zog:"weight_tonnes"`
	VesselID     *string     `json:"vessel_id" zog:"vessel_id"`
	Origin       *LocationIn `json:"origin" zog:"origin"`
	Destination  *LocationIn `json:"destination" zog:"destination"`
}

var editCargoSchema = z.Struct(z.Shape{
	"ID":           uuidRule(),
	"Description":  z.Ptr(cargoDescriptionRule()),
	"WeightTonnes": z.Ptr(weightRule()),
	"VesselID":     z.Ptr(uuidRule()),
	"Origin":       z.Ptr(locationSchema()),
	"Destination":  z.Ptr(locationSchema()),
})

func (in *EditCargoIn) Schema() *z.StructSchema { return editCargoSchema }

func (in *EditCargoIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := httpx.Decode(r, in); err != nil {
		return err
	}
	var err error
	in.Version, err = httpx.IfMatch(r)
	return err
}

func (in EditCargoIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// Changes returns validated, normalized edits.
func (in EditCargoIn) Changes() service.CargoChanges {
	changes := service.CargoChanges{WeightTonnes: in.WeightTonnes}
	if in.Description != nil {
		changes.Description = new(strings.TrimSpace(*in.Description))
	}
	if in.VesselID != nil {
		changes.VesselID = new(uuid.MustParse(*in.VesselID))
	}
	if in.Origin != nil {
		changes.Origin = new(in.Origin.Location())
	}
	if in.Destination != nil {
		changes.Destination = new(in.Destination.Location())
	}
	return changes
}

// CargoStatusIn is PATCH /cargoes/{id}/status (UC-05). Cancelling has its own route, so cancelled is not
// a value here.
type CargoStatusIn struct {
	ID      string `json:"-" zog:"id"`
	Version int64  `json:"-"`
	Status  string `json:"status" zog:"status"`
}

var cargoStatusSchema = z.Struct(z.Shape{
	"ID": uuidRule(),
	"Status": z.String().Required(z.Message("is required")).OneOf([]string{
		string(entity.CargoStatusPending), string(entity.CargoStatusInTransit), string(entity.CargoStatusDelivered),
	}, z.Message("must be pending, in_transit or delivered; cancel through POST /cargoes/{id}/cancel")),
})

// Schema implements httpx.RequestBody.
func (in *CargoStatusIn) Schema() *z.StructSchema { return cargoStatusSchema }

// Parse implements In.
func (in *CargoStatusIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := httpx.Decode(r, in); err != nil {
		return err
	}
	var err error
	in.Version, err = httpx.IfMatch(r)
	return err
}

// CargoID is the cargo to change. Call it only after Parse succeeded.
func (in CargoStatusIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// CancelCargoIn accepts a path and an If-Match header, with no fields in the body.
type CancelCargoIn struct {
	ID      string `json:"-" zog:"id"`
	Version int64  `json:"-"`
}

func (in *CancelCargoIn) Schema() *z.StructSchema { return idPathSchema }

func (in *CancelCargoIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := httpx.DecodeOptional(r, in); err != nil {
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
		_, _, ok := keyOfCursor(*cursor)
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
	at, id, _ := keyOfCursor(in.Cursor)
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
	return httpx.JSON(w, o.status, o.body, o.headers())
}

func (o CargoOut) headers() httpx.JSONOptions {
	return httpx.JSONOptions{Version: o.body.Version, Location: o.location}
}

// BookingAnswer is the 201 of a booking, encoded so a retry with its key replays it (Q16).
func BookingAnswer(c entity.Cargo) (entity.Answer, error) {
	out := CargoCreated(c)
	return httpx.Encode(out.status, out.body, out.headers())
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
		out.NextCursor = new(pageCursor(last.CreatedAt, last.ID))
	}
	return out
}

func (o CargoListOut) Send(w http.ResponseWriter) error {
	return httpx.JSON(w, http.StatusOK, o, httpx.JSONOptions{})
}
