//go:build integration

package database_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/database/sqlctest"
	"github.com/mayckol/gofloat/internal/testdb"
)

// The rows go through the code sqlc generated from sqlctest/ with the numeric override of sqlc.yaml,
// so Lat and Lon are float64 and *float64 only while that override is right: this file does not
// compile against generated pgtype.Numeric fields.
func TestNumericCoordinatesRoundTripThroughGeneratedCode(t *testing.T) {
	pool, _ := testdb.New(t)
	schema, err := os.ReadFile("sqlctest/schema.sql")
	require.NoError(t, err)
	_, err = pool.Exec(t.Context(), string(schema))
	require.NoError(t, err)
	queries := sqlctest.New(pool)

	tests := []struct {
		name    string
		lat     float64
		lon     *float64
		wantLat float64
		wantLon *float64
	}{
		{name: "six decimals", lat: -23.550520, lon: new(-46.633308), wantLat: -23.550520, wantLon: new(-46.633308)},
		{name: "upper bounds", lat: 90, lon: new(180.0), wantLat: 90, wantLon: new(180.0)},
		{name: "lower bounds", lat: -90, lon: new(-180.0), wantLat: -90, wantLon: new(-180.0)},
		// numeric(9,6) rounds a 7th decimal instead of rejecting it, so validation in 2.1 must not
		// count on the database to refuse extra precision.
		{name: "seventh decimal is rounded", lat: 1.2345678, lon: new(1.2345678), wantLat: 1.234568, wantLon: new(1.234568)},
		{name: "null lon", lat: 12.5, lon: nil, wantLat: 12.5, wantLon: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := queries.InsertCoordinate(t.Context(), sqlctest.InsertCoordinateParams{Lat: tt.lat, Lon: tt.lon})
			require.NoError(t, err)

			got, err := queries.GetCoordinate(t.Context(), id)
			require.NoError(t, err)
			assert.Equal(t, tt.wantLat, got.Lat, "lat")
			assert.Equal(t, tt.wantLon, got.Lon, "lon")
		})
	}
}
