package dto

import (
	"encoding/base64"
	"net/http"
	"regexp"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/internal/service"
)

var (
	_ In  = (*GetFacilityIn)(nil)
	_ In  = (*ListFacilitiesIn)(nil)
	_ In  = (*CreateFacilityIn)(nil)
	_ In  = (*EditFacilityIn)(nil)
	_ In  = (*FacilityVersionIn)(nil)
	_ Out = FacilityOut{}
	_ Out = FacilityListOut{}
)

// The same patterns as the CHECKs of migration 000003.
var (
	facilityCodePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{2,15}$`)
	unlocodePattern     = regexp.MustCompile(`^[A-Z]{2}[A-Z2-9]{3}$`)
	// notBlank needs one character that is not a space. Zog's Trim does not change a value it only validates.
	notBlank = regexp.MustCompile(`\S`)
)

func kindRule() *z.StringSchema[string] {
	return z.String().OneOf(entity.FacilityKinds, z.Message("must be seaport, airport, terminal, warehouse or depot"))
}

func latitudeRule() *z.NumberSchema[float64] {
	return z.Float64().GTE(-90, z.Message("must be at least -90")).LTE(90, z.Message("must be at most 90"))
}

func longitudeRule() *z.NumberSchema[float64] {
	return z.Float64().GTE(-180, z.Message("must be at least -180")).LTE(180, z.Message("must be at most 180"))
}

func nameRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).
		Match(notBlank, z.Message("must not be blank")).
		Max(120, z.Message("must be at most 120 characters"))
}

func facilityCodeRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).
		Match(facilityCodePattern, z.Message("must be 3 to 16 capital letters, digits or hyphens"))
}

// GetFacilityIn is the path of GET /facilities/{code}.
type GetFacilityIn struct {
	Code string `zog:"code"`
}

var getFacilitySchema = z.Struct(z.Shape{"Code": facilityCodeRule()})

// Schema implements handlers.RequestBody.
func (in *GetFacilityIn) Schema() *z.StructSchema { return getFacilitySchema }

// Parse implements In.
func (in *GetFacilityIn) Parse(r *http.Request) error {
	in.Code = chi.URLParam(r, "code")
	return handlers.Validate(in)
}

// ListFacilitiesIn is the query of GET /facilities. Cursor is the next_cursor of the page before.
type ListFacilitiesIn struct {
	Limit           int    `zog:"limit"`
	Cursor          string `zog:"cursor"`
	Kind            string `zog:"kind"`
	IncludeInactive bool   `zog:"include_inactive"`
}

var listFacilitiesSchema = z.Struct(z.Shape{
	"Limit": z.Int().Default(20).
		GTE(1, z.Message("must be at least 1")).
		LTE(100, z.Message("must be at most 100")),
	"Cursor": z.String().TestFunc(func(cursor *string, _ z.Ctx) bool {
		_, ok := codeOfCursor(*cursor)
		return ok
	}, z.Message("is not a cursor this API returned")),
	"Kind":            kindRule(),
	"IncludeInactive": z.Bool(),
})

// Schema implements handlers.RequestBody.
func (in *ListFacilitiesIn) Schema() *z.StructSchema { return listFacilitiesSchema }

// Parse implements In.
func (in *ListFacilitiesIn) Parse(r *http.Request) error { return handlers.ParseQuery(r, in) }

// Query is the page to list. Call it only after Parse succeeded.
func (in *ListFacilitiesIn) Query() service.FacilityListQuery {
	afterCode, _ := codeOfCursor(in.Cursor)
	return service.FacilityListQuery{
		AfterCode:       afterCode,
		Kind:            in.Kind,
		IncludeInactive: in.IncludeInactive,
		Limit:           in.Limit,
	}
}

// A cursor is the last code of a page, in URL-safe base64, so clients treat it as opaque.
func cursorOfCode(code string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(code))
}

// codeOfCursor returns the code cursor holds. The empty cursor, the first page, holds the empty code.
func codeOfCursor(cursor string) (string, bool) {
	code, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || (cursor != "" && !facilityCodePattern.Match(code)) {
		return "", false
	}
	return string(code), true
}

// CreateFacilityIn is the body of POST /facilities. The coordinates are pointers so that a missing one
// is refused while 0 is accepted.
type CreateFacilityIn struct {
	Code          string     `json:"code" zog:"code"`
	UNLOCODE      *string    `json:"unlocode" zog:"unlocode"`
	Name          string     `json:"name" zog:"name"`
	Kind          string     `json:"kind" zog:"kind"`
	Latitude      *float64   `json:"latitude" zog:"latitude"`
	Longitude     *float64   `json:"longitude" zog:"longitude"`
	OwnerClientID *uuid.UUID `json:"owner_client_id" zog:"owner_client_id"`
}

var createFacilitySchema = z.Struct(z.Shape{
	"Code":      facilityCodeRule(),
	"UNLOCODE":  z.Ptr(z.String().Match(unlocodePattern, z.Message("must be a UN/LOCODE such as NLRTM"))),
	"Name":      nameRule(),
	"Kind":      kindRule().Required(z.Message("is required")),
	"Latitude":  z.Ptr(latitudeRule()).NotNil(z.Message("is required")),
	"Longitude": z.Ptr(longitudeRule()).NotNil(z.Message("is required")),
})

// Schema implements handlers.RequestBody.
func (in *CreateFacilityIn) Schema() *z.StructSchema { return createFacilitySchema }

// Parse implements In.
func (in *CreateFacilityIn) Parse(r *http.Request) error { return handlers.Decode(r, in) }

// Facility is the facility to create. Call it only after Parse succeeded.
func (in *CreateFacilityIn) Facility() entity.Facility {
	return entity.Facility{
		Code:          in.Code,
		UNLOCODE:      in.UNLOCODE,
		Name:          in.Name,
		Kind:          entity.FacilityKind(in.Kind),
		Latitude:      *in.Latitude,
		Longitude:     *in.Longitude,
		OwnerClientID: in.OwnerClientID,
	}
}

// EditFacilityIn is PATCH /facilities/{code}: the fields to change, and the version in If-Match.
// A field left out stays as it is.
type EditFacilityIn struct {
	Code      string   `json:"-" zog:"code"`
	Version   int64    `json:"-"`
	Name      *string  `json:"name" zog:"name"`
	Kind      *string  `json:"kind" zog:"kind"`
	Latitude  *float64 `json:"latitude" zog:"latitude"`
	Longitude *float64 `json:"longitude" zog:"longitude"`
}

var editFacilitySchema = z.Struct(z.Shape{
	"Code":      facilityCodeRule(),
	"Name":      z.Ptr(nameRule()),
	"Kind":      z.Ptr(kindRule()),
	"Latitude":  z.Ptr(latitudeRule()),
	"Longitude": z.Ptr(longitudeRule()),
})

// Schema implements handlers.RequestBody.
func (in *EditFacilityIn) Schema() *z.StructSchema { return editFacilitySchema }

// Parse implements In. The body is checked before If-Match, as the request pipeline orders them.
func (in *EditFacilityIn) Parse(r *http.Request) error {
	in.Code = chi.URLParam(r, "code")
	if err := handlers.Decode(r, in); err != nil {
		return err
	}
	var err error
	in.Version, err = handlers.IfMatch(r)
	return err
}

// Changes are the fields to change. Call it only after Parse succeeded.
func (in *EditFacilityIn) Changes() entity.FacilityChanges {
	return entity.FacilityChanges{
		Name:      in.Name,
		Kind:      (*entity.FacilityKind)(in.Kind),
		Latitude:  in.Latitude,
		Longitude: in.Longitude,
	}
}

// FacilityVersionIn is the code and the If-Match version of POST /facilities/{code}/deactivate and /reactivate.
type FacilityVersionIn struct {
	Code    string `zog:"code"`
	Version int64
}

var facilityVersionSchema = z.Struct(z.Shape{"Code": facilityCodeRule()})

// Schema implements handlers.RequestBody.
func (in *FacilityVersionIn) Schema() *z.StructSchema { return facilityVersionSchema }

// Parse implements In.
func (in *FacilityVersionIn) Parse(r *http.Request) error {
	in.Code = chi.URLParam(r, "code")
	if err := handlers.Validate(in); err != nil {
		return err
	}
	var err error
	in.Version, err = handlers.IfMatch(r)
	return err
}

// FacilityOut is one facility as the API returns it, with its version as the ETag.
type FacilityOut struct {
	status   int
	location string
	body     facilityBody
}

type facilityBody struct {
	Code          string     `json:"code"`
	UNLOCODE      *string    `json:"unlocode"`
	Name          string     `json:"name"`
	Kind          string     `json:"kind"`
	Latitude      float64    `json:"latitude"`
	Longitude     float64    `json:"longitude"`
	OwnerClientID *uuid.UUID `json:"owner_client_id"`
	Active        bool       `json:"active"`
	Version       int64      `json:"version"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// FacilityFound is the 200 answer of a read.
func FacilityFound(f entity.Facility) FacilityOut {
	return FacilityOut{status: http.StatusOK, body: facilityBodyOf(f)}
}

// FacilityCreated is the 201 answer of a create, with the facility's Location.
func FacilityCreated(f entity.Facility) FacilityOut {
	return FacilityOut{status: http.StatusCreated, location: "/api/v1/facilities/" + f.Code, body: facilityBodyOf(f)}
}

// Send implements Out.
func (o FacilityOut) Send(w http.ResponseWriter) error {
	return handlers.JSON(w, o.status, o.body, handlers.JSONOptions{Version: o.body.Version, Location: o.location})
}

// FacilityListOut is one page of facilities: {"data": [...], "next_cursor": "..." | null}.
type FacilityListOut struct {
	Data       []facilityBody `json:"data"`
	NextCursor *string        `json:"next_cursor"`
}

// FacilityList is the 200 answer of a list.
func FacilityList(page service.FacilityPage) FacilityListOut {
	out := FacilityListOut{Data: make([]facilityBody, 0, len(page.Facilities))}
	for _, f := range page.Facilities {
		out.Data = append(out.Data, facilityBodyOf(f))
	}
	if page.NextCode != "" {
		cursor := cursorOfCode(page.NextCode)
		out.NextCursor = &cursor
	}
	return out
}

// Send implements Out.
func (o FacilityListOut) Send(w http.ResponseWriter) error {
	return handlers.JSON(w, http.StatusOK, o, handlers.JSONOptions{})
}

func facilityBodyOf(f entity.Facility) facilityBody {
	return facilityBody{
		Code:          f.Code,
		UNLOCODE:      f.UNLOCODE,
		Name:          f.Name,
		Kind:          string(f.Kind),
		Latitude:      f.Latitude,
		Longitude:     f.Longitude,
		OwnerClientID: f.OwnerClientID,
		Active:        f.Active(),
		Version:       f.Version,
		CreatedAt:     f.CreatedAt,
		UpdatedAt:     f.UpdatedAt,
	}
}
