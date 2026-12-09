package dto

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/service"
)

var (
	_ In  = (*VesselIDIn)(nil)
	_ In  = (*ListVesselsIn)(nil)
	_ In  = (*CreateVesselIn)(nil)
	_ In  = (*EditVesselIn)(nil)
	_ In  = (*MoveVesselIn)(nil)
	_ In  = (*DeleteVesselIn)(nil)
	_ In  = (*CorrectPositionIn)(nil)
	_ Out = VesselOut{}
	_ Out = VesselListOut{}
	_ Out = PositionOut{}
)

func vesselIDRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).UUID(z.Message("must be a UUID"))
}

// vesselNameRule counts the name after trimming, as it is stored (A11).
func vesselNameRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).TestFunc(func(name *string, _ z.Ctx) bool {
		length := utf8.RuneCountInString(strings.TrimSpace(*name))
		return length >= 1 && length <= 100
	}, z.Message("must be 1 to 100 characters, not counting spaces around it"))
}

// capacityRule is Required because Zog skips the rules of a zero number that is not: a capacity of 0 must
// fail GT(0). A missing capacity is caught before, by the pointer's NotNil.
func capacityRule() *z.NumberSchema[float64] {
	return z.Float64().Required(z.Message("must be greater than 0")).GT(0, z.Message("must be greater than 0")).
		LTE(1_000_000, z.Message("must be at most 1000000")).
		TestFunc(atMostDecimals(3), z.Message("must have at most 3 decimals"))
}

// VesselIDIn is the vessel id of a path such as GET /vessels/{id}.
type VesselIDIn struct {
	ID string `zog:"id"`
}

var vesselIDSchema = z.Struct(z.Shape{"ID": vesselIDRule()})

// Schema implements handlers.RequestBody.
func (in *VesselIDIn) Schema() *z.StructSchema { return vesselIDSchema }

// Parse implements In.
func (in *VesselIDIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	return handlers.Validate(in)
}

// VesselID is the id. Call it only after Parse succeeded.
func (in *VesselIDIn) VesselID() uuid.UUID { return uuid.MustParse(in.ID) }

// ListVesselsIn is the query of GET /vessels. Cursor is the next_cursor of the page before.
type ListVesselsIn struct {
	Limit          int    `zog:"limit"`
	Cursor         string `zog:"cursor"`
	IncludeDeleted bool   `zog:"include_deleted"`
}

var listVesselsSchema = z.Struct(z.Shape{
	"Limit": z.Int().Default(20).
		GTE(1, z.Message("must be at least 1")).
		LTE(100, z.Message("must be at most 100")),
	"Cursor": z.String().TestFunc(func(cursor *string, _ z.Ctx) bool {
		_, _, ok := vesselKeyOfCursor(*cursor)
		return ok
	}, z.Message("is not a cursor this API returned")),
	"IncludeDeleted": z.Bool(),
})

// Schema implements handlers.RequestBody.
func (in *ListVesselsIn) Schema() *z.StructSchema { return listVesselsSchema }

// Parse implements In.
func (in *ListVesselsIn) Parse(r *http.Request) error { return handlers.ParseQuery(r, in) }

// Query is the page to list. Call it only after Parse succeeded.
func (in *ListVesselsIn) Query() service.VesselListQuery {
	createdAt, id, _ := vesselKeyOfCursor(in.Cursor)
	return service.VesselListQuery{AfterCreatedAt: createdAt, AfterID: id, IncludeDeleted: in.IncludeDeleted, Limit: in.Limit}
}

// A vessel cursor is the sort key of the last vessel of a page, created_at and id, in URL-safe base64.
func vesselCursor(v entity.Vessel) string {
	return base64.RawURLEncoding.EncodeToString([]byte(v.CreatedAt.Format(time.RFC3339Nano) + "_" + v.ID.String()))
}

// vesselKeyOfCursor returns the key cursor holds. The empty cursor, the first page, holds the zero key.
func vesselKeyOfCursor(cursor string) (time.Time, uuid.UUID, bool) {
	if cursor == "" {
		return time.Time{}, uuid.Nil, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	createdAt, id, found := strings.Cut(string(raw), "_")
	at, timeErr := time.Parse(time.RFC3339Nano, createdAt)
	parsedID, idErr := uuid.Parse(id)
	if !found || timeErr != nil || idErr != nil {
		return time.Time{}, uuid.Nil, false
	}
	return at, parsedID, true
}

// CreateVesselIn is the body of POST /vessels. A missing or null location registers the vessel with none.
type CreateVesselIn struct {
	Name           string      `json:"name" zog:"name"`
	CapacityTonnes *float64    `json:"capacity_tonnes" zog:"capacity_tonnes"`
	Location       *LocationIn `json:"location" zog:"location"`
}

var createVesselSchema = z.Struct(z.Shape{
	"Name":           vesselNameRule(),
	"CapacityTonnes": z.Ptr(capacityRule()).NotNil(z.Message("is required")),
	"Location":       z.Ptr(locationSchema()),
})

// Schema implements handlers.RequestBody.
func (in *CreateVesselIn) Schema() *z.StructSchema { return createVesselSchema }

// Parse implements In.
func (in *CreateVesselIn) Parse(r *http.Request) error { return handlers.Decode(r, in) }

// TrimmedName is the name as it is stored. Call it only after Parse succeeded.
func (in *CreateVesselIn) TrimmedName() string { return strings.TrimSpace(in.Name) }

// Location is the location to give the vessel, nil for none.
func (in *CreateVesselIn) LocationOrNil() *entity.Location {
	if in.Location == nil {
		return nil
	}
	l := in.Location.Location()
	return &l
}

// EditVesselIn is PATCH /vessels/{id}: the name or capacity, and the version in If-Match. The location
// is not a field here: it changes only through PUT /vessels/{id}/location (Q24).
type EditVesselIn struct {
	ID             string   `json:"-" zog:"id"`
	Version        int64    `json:"-"`
	Name           *string  `json:"name" zog:"name"`
	CapacityTonnes *float64 `json:"capacity_tonnes" zog:"capacity_tonnes"`
}

var editVesselSchema = z.Struct(z.Shape{
	"ID":             vesselIDRule(),
	"Name":           z.Ptr(vesselNameRule()),
	"CapacityTonnes": z.Ptr(capacityRule()),
})

// Schema implements handlers.RequestBody.
func (in *EditVesselIn) Schema() *z.StructSchema { return editVesselSchema }

// Parse implements In. The body is checked before If-Match, as the request pipeline orders them.
func (in *EditVesselIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := handlers.Decode(r, in); err != nil {
		return err
	}
	var err error
	in.Version, err = handlers.IfMatch(r)
	return err
}

// VesselID is the id. Call it only after Parse succeeded.
func (in *EditVesselIn) VesselID() uuid.UUID { return uuid.MustParse(in.ID) }

// Changes are the fields to change, with the name trimmed as it is stored.
func (in *EditVesselIn) Changes() entity.VesselChanges {
	c := entity.VesselChanges{CapacityTonnes: in.CapacityTonnes}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		c.Name = &name
	}
	return c
}

// MoveVesselIn is PUT /vessels/{id}/location: {"location": {...}} replaces the whole location, and
// If-Match is optional (Q24).
type MoveVesselIn struct {
	ID       string      `json:"-" zog:"id"`
	Version  *int64      `json:"-"`
	Location *LocationIn `json:"location" zog:"location"`
}

var moveVesselSchema = z.Struct(z.Shape{
	"ID":       vesselIDRule(),
	"Location": z.Ptr(locationSchema()).NotNil(z.Message("is required")),
})

// Schema implements handlers.RequestBody.
func (in *MoveVesselIn) Schema() *z.StructSchema { return moveVesselSchema }

// Parse implements In. A missing or null location fails validation (422).
func (in *MoveVesselIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	if err := handlers.Decode(r, in); err != nil {
		return err
	}
	if r.Header.Get("If-Match") == "" {
		return nil
	}
	version, err := handlers.IfMatch(r)
	in.Version = &version
	return err
}

// VesselID is the id. Call it only after Parse succeeded.
func (in *MoveVesselIn) VesselID() uuid.UUID { return uuid.MustParse(in.ID) }

// NewLocation is the location to move to. Call it only after Parse succeeded.
func (in *MoveVesselIn) NewLocation() entity.Location { return in.Location.Location() }

// DeleteVesselIn is DELETE /vessels/{id} with the version in If-Match.
type DeleteVesselIn struct {
	VesselIDIn
	Version int64
}

// Parse implements In.
func (in *DeleteVesselIn) Parse(r *http.Request) error {
	if err := in.VesselIDIn.Parse(r); err != nil {
		return err
	}
	var err error
	in.Version, err = handlers.IfMatch(r)
	return err
}

// CorrectPositionIn is POST /vessels/{id}/positions/{position_id}/correction: the right location and
// the reason (UC-14).
type CorrectPositionIn struct {
	ID         string      `json:"-" zog:"id"`
	PositionID string      `json:"-" zog:"position_id"`
	Location   *LocationIn `json:"location" zog:"location"`
	Note       string      `json:"note" zog:"note"`
}

var correctPositionSchema = z.Struct(z.Shape{
	"ID":         vesselIDRule(),
	"PositionID": z.String().Required(z.Message("is required")).UUID(z.Message("must be a UUID")),
	"Location":   z.Ptr(locationSchema()).NotNil(z.Message("is required")),
	"Note": z.String().Required(z.Message("is required")).
		Match(notBlank, z.Message("must not be blank")).
		Max(500, z.Message("must be at most 500 characters")),
})

// Schema implements handlers.RequestBody.
func (in *CorrectPositionIn) Schema() *z.StructSchema { return correctPositionSchema }

// Parse implements In.
func (in *CorrectPositionIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	in.PositionID = chi.URLParam(r, "position_id")
	return handlers.Decode(r, in)
}

// VesselID and Position are the ids. Call them only after Parse succeeded.
func (in *CorrectPositionIn) VesselID() uuid.UUID { return uuid.MustParse(in.ID) }

// Position is the id of the position to correct.
func (in *CorrectPositionIn) Position() uuid.UUID { return uuid.MustParse(in.PositionID) }

// VesselOut is one vessel as the caller may see it, with its version as the ETag.
type VesselOut struct {
	status   int
	location string
	body     vesselBody
}

type vesselBody struct {
	ID             uuid.UUID    `json:"id"`
	Name           string       `json:"name"`
	CapacityTonnes float64      `json:"capacity_tonnes"`
	Location       *LocationOut `json:"location"`
	Version        int64        `json:"version"`
	CreatedAt      time.Time    `json:"created_at"`
	CreatedBy      uuid.UUID    `json:"created_by"`
	UpdatedAt      time.Time    `json:"updated_at"`
	UpdatedBy      uuid.UUID    `json:"updated_by"`
	DeletedAt      *time.Time   `json:"deleted_at"`
	DeletedBy      *uuid.UUID   `json:"deleted_by"`
}

// VesselFound is the 200 answer of a read or a change.
func VesselFound(v entity.Vessel) VesselOut {
	return VesselOut{status: http.StatusOK, body: vesselBodyOf(v)}
}

// VesselCreated is the 201 answer of a create, with the vessel's Location.
func VesselCreated(v entity.Vessel) VesselOut {
	return VesselOut{status: http.StatusCreated, location: "/api/v1/vessels/" + v.ID.String(), body: vesselBodyOf(v)}
}

// Send implements Out.
func (o VesselOut) Send(w http.ResponseWriter) error {
	return handlers.JSON(w, o.status, o.body, handlers.JSONOptions{Version: o.body.Version, Location: o.location})
}

// VesselListOut is one page of vessels: {"data": [...], "next_cursor": "..." | null}.
type VesselListOut struct {
	Data       []vesselBody `json:"data"`
	NextCursor *string      `json:"next_cursor"`
}

// VesselList is the 200 answer of a list.
func VesselList(page service.VesselPage) VesselListOut {
	out := VesselListOut{Data: make([]vesselBody, 0, len(page.Vessels))}
	for _, v := range page.Vessels {
		out.Data = append(out.Data, vesselBodyOf(v))
	}
	if page.More {
		cursor := vesselCursor(page.Vessels[len(page.Vessels)-1])
		out.NextCursor = &cursor
	}
	return out
}

// Send implements Out.
func (o VesselListOut) Send(w http.ResponseWriter) error {
	return handlers.JSON(w, http.StatusOK, o, handlers.JSONOptions{})
}

// PositionOut is the 201 answer of a position correction.
type PositionOut struct {
	ID         uuid.UUID   `json:"id"`
	VesselID   uuid.UUID   `json:"vessel_id"`
	Location   LocationOut `json:"location"`
	RecordedAt time.Time   `json:"recorded_at"`
	CorrectsID *uuid.UUID  `json:"corrects_id"`
	Note       *string     `json:"note"`
}

// PositionCreated is the 201 answer of a correction.
func PositionCreated(p entity.VesselPosition) PositionOut {
	return PositionOut{
		ID: p.ID, VesselID: p.VesselID, Location: locationOut(p.Location),
		RecordedAt: p.RecordedAt, CorrectsID: p.CorrectsID, Note: p.Note,
	}
}

// Send implements Out.
func (o PositionOut) Send(w http.ResponseWriter) error {
	return handlers.JSON(w, http.StatusCreated, o, handlers.JSONOptions{})
}

func vesselBodyOf(v entity.Vessel) vesselBody {
	body := vesselBody{
		ID:             v.ID,
		Name:           v.Name,
		CapacityTonnes: v.CapacityTonnes,
		Version:        v.Version,
		CreatedAt:      v.CreatedAt,
		CreatedBy:      v.CreatedBy,
		UpdatedAt:      v.UpdatedAt,
		UpdatedBy:      v.UpdatedBy,
		DeletedAt:      v.DeletedAt,
	}
	if v.Deleted() {
		body.DeletedBy = &v.DeletedBy
	}
	if v.Location != nil {
		l := locationOut(*v.Location)
		body.Location = &l
	}
	return body
}
