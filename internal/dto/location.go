package dto

import (
	"strconv"
	"strings"

	z "github.com/Oudwins/zog"

	"github.com/mayckol/gofloat/internal/entity"
)

// Coordinates are numeric(9,6): Postgres would round a 7th decimal without an error, so it is refused here (A6).
const coordinateDecimals = 6

func latitudeRule() *z.NumberSchema[float64] {
	return z.Float64().GTE(-90, z.Message("must be at least -90")).LTE(90, z.Message("must be at most 90")).
		TestFunc(atMostDecimals(coordinateDecimals), z.Message("must have at most 6 decimals"))
}

func longitudeRule() *z.NumberSchema[float64] {
	return z.Float64().GTE(-180, z.Message("must be at least -180")).LTE(180, z.Message("must be at most 180")).
		TestFunc(atMostDecimals(coordinateDecimals), z.Message("must have at most 6 decimals"))
}

// atMostDecimals accepts a number written with at most n decimals. The shortest form strconv writes for a
// float64 is the decimal the client sent whenever it has at most 15 significant digits, which covers every
// numeric column here (numeric(9,6) and numeric(12,3)).
func atMostDecimals(n int) func(value *float64, _ z.Ctx) bool {
	return func(value *float64, _ z.Ctx) bool {
		_, fraction, _ := strings.Cut(strconv.FormatFloat(*value, 'f', -1, 64), ".")
		return len(fraction) <= n
	}
}

// noteRule checks the note of a location report: why a position was corrected, or what a tracking entry
// adds. Optional unless the caller adds Required.
func noteRule() *z.StringSchema[string] {
	return z.String().Match(notBlank, z.Message("must not be blank")).
		Max(500, z.Message("must be at most 500 characters"))
}

// LocationIn is a location a client sends (A6): coordinates, a facility code, or both.
type LocationIn struct {
	Latitude     *float64 `json:"latitude" zog:"latitude"`
	Longitude    *float64 `json:"longitude" zog:"longitude"`
	FacilityCode *string  `json:"facility_code" zog:"facility_code"`
}

// locationSchema checks a location. The rules that span fields report on the location itself.
func locationSchema() *z.StructSchema {
	return z.Struct(z.Shape{
		"Latitude":     z.Ptr(latitudeRule()),
		"Longitude":    z.Ptr(longitudeRule()),
		"FacilityCode": z.Ptr(facilityCodeRule()),
	}).TestFunc(func(value any, _ z.Ctx) bool {
		l := locationOf(value)
		return l == nil || (l.Latitude == nil) == (l.Longitude == nil)
	}, z.Message("must have both latitude and longitude, or neither")).TestFunc(func(value any, _ z.Ctx) bool {
		l := locationOf(value)
		return l == nil || l.Latitude != nil || l.Longitude != nil || l.FacilityCode != nil
	}, z.Message("must have coordinates, a facility_code, or both"))
}

// locationOf reads the coordinate and facility fields shared by vessel and cargo inputs.
func locationOf(value any) *entity.Location {
	if in, ok := value.(interface{ Location() entity.Location }); ok {
		location := in.Location()
		return &location
	}
	return nil
}

// Location is the location to resolve and store. Call it only after the location passed its schema.
func (in LocationIn) Location() entity.Location {
	return entity.Location{Latitude: in.Latitude, Longitude: in.Longitude, FacilityCode: in.FacilityCode}
}

// LocationOut is a location as the API returns it. The customer view has no coordinates (Q34), and a
// null facility_code means at sea.
type LocationOut struct {
	Latitude     *float64 `json:"latitude,omitempty"`
	Longitude    *float64 `json:"longitude,omitempty"`
	FacilityCode *string  `json:"facility_code"`
}

func locationOut(l entity.Location) LocationOut {
	return LocationOut{Latitude: l.Latitude, Longitude: l.Longitude, FacilityCode: l.FacilityCode}
}
