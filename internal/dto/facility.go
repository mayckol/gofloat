package dto

import (
	"net/http"
	"regexp"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

var (
	_ In  = (*GetFacilityIn)(nil)
	_ In  = (*CreateFacilityIn)(nil)
	_ Out = FacilityOut{}
)

// The same patterns as the CHECKs of migration 000003.
var (
	facilityCodePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{2,15}$`)
	unlocodePattern     = regexp.MustCompile(`^[A-Z]{2}[A-Z2-9]{3}$`)
	// notBlank needs one character that is not a space. Zog's Trim does not change a value it only validates.
	notBlank = regexp.MustCompile(`\S`)
)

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
	"Code":     facilityCodeRule(),
	"UNLOCODE": z.Ptr(z.String().Match(unlocodePattern, z.Message("must be a UN/LOCODE such as NLRTM"))),
	"Name": z.String().Required(z.Message("is required")).
		Match(notBlank, z.Message("must not be blank")).
		Max(120, z.Message("must be at most 120 characters")),
	"Kind": z.String().Required(z.Message("is required")).
		OneOf(entity.FacilityKinds, z.Message("must be seaport, airport, terminal, warehouse or depot")),
	"Latitude": z.Ptr(z.Float64().
		GTE(-90, z.Message("must be at least -90")).
		LTE(90, z.Message("must be at most 90"))).NotNil(z.Message("is required")),
	"Longitude": z.Ptr(z.Float64().
		GTE(-180, z.Message("must be at least -180")).
		LTE(180, z.Message("must be at most 180"))).NotNil(z.Message("is required")),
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
