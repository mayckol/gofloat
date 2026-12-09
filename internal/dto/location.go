package dto

import (
	"math"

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

// atMostDecimals accepts a number written with at most n decimals. A JSON number such as 1.1 is not exact
// in binary, so the scaled value only has to be within rounding error of a whole number: for the largest
// values here (1e9 once scaled) that error is about 1e-7, and one more decimal moves it by at least 1e-3.
func atMostDecimals(n int) func(value *float64, _ z.Ctx) bool {
	scale := math.Pow10(n)
	return func(value *float64, _ z.Ctx) bool {
		scaled := *value * scale
		return math.Abs(scaled-math.Round(scaled)) < 1e-4
	}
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
