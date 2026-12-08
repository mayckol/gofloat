package entity_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestNewLogisticsSiteValidatesCatalogFields(t *testing.T) {
	owner := uuid.MustParse("019af0d0-0000-7000-8000-000000000003")
	unlocode := "NLRTM"
	invalidUnlocode := "USL0S"
	for _, tt := range []struct {
		name      string
		code      string
		owner     *uuid.UUID
		unlocode  *string
		kind      entity.LogisticsSiteKind
		latitude  float64
		longitude float64
		wantField string
	}{
		{name: "public endpoints", code: "BRSSZ", kind: entity.LogisticsSiteKindSeaport, latitude: -90, longitude: 180},
		{name: "public code must be a UN/LOCODE", code: "WH-OWN", kind: entity.LogisticsSiteKindWarehouse, wantField: "code"},
		{name: "explicit public UN/LOCODE matches", code: "NLRTM", unlocode: &unlocode, kind: entity.LogisticsSiteKindTerminal, latitude: 90, longitude: -180},
		{name: "public UN/LOCODE mismatch", code: "BRSSZ", unlocode: &unlocode, kind: entity.LogisticsSiteKindTerminal, wantField: "unlocode"},
		{name: "private minimum code length", code: "A-1", owner: &owner, kind: entity.LogisticsSiteKindDepot, latitude: 1.234567},
		{name: "private maximum code length", code: "A123456789012345", owner: &owner, kind: entity.LogisticsSiteKindWarehouse},
		{name: "private code too short", code: "A1", owner: &owner, kind: entity.LogisticsSiteKindWarehouse, wantField: "code"},
		{name: "private code too long", code: "A1234567890123456", owner: &owner, kind: entity.LogisticsSiteKindWarehouse, wantField: "code"},
		{name: "private code must begin with a letter or digit", code: "-ABC", owner: &owner, kind: entity.LogisticsSiteKindWarehouse, wantField: "code"},
		{name: "private UN/LOCODE can differ", code: "WH-OWN", owner: &owner, unlocode: &unlocode, kind: entity.LogisticsSiteKindWarehouse},
		{name: "invalid UN/LOCODE digit", code: "WH-OWN", owner: &owner, unlocode: &invalidUnlocode, kind: entity.LogisticsSiteKindWarehouse, wantField: "unlocode"},
		{name: "airport", code: "USLAX", kind: entity.LogisticsSiteKindAirport},
		{name: "unknown kind", code: "USLAX", kind: "rail-yard", wantField: "kind"},
		{name: "latitude just out of range", code: "BRSSZ", kind: entity.LogisticsSiteKindSeaport, latitude: 90.000001, wantField: "latitude"},
		{name: "longitude just out of range", code: "BRSSZ", kind: entity.LogisticsSiteKindSeaport, longitude: -180.000001, wantField: "longitude"},
		{name: "would round at storage precision", code: "BRSSZ", kind: entity.LogisticsSiteKindSeaport, latitude: 1.2345678, wantField: "latitude"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := entity.NewLogisticsSite{
				Code: tt.code, Name: "Catalog site", OwnerClientID: tt.owner, Unlocode: tt.unlocode,
				Kind: tt.kind, Latitude: tt.latitude, Longitude: tt.longitude,
			}
			err := in.Validate()
			if tt.wantField == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, apperr.ErrValidation)
			var problem *apperr.Error
			require.ErrorAs(t, err, &problem)
			require.Len(t, problem.Fields, 1)
			require.Equal(t, tt.wantField, problem.Fields[0].Field)
			require.NotEmpty(t, problem.Fields[0].Message)
		})
	}
}

func TestLogisticsSitePatchValidatesNameByCharacterCount(t *testing.T) {
	for _, tt := range []struct {
		name, value string
		valid       bool
	}{
		{name: "200 multibyte characters", value: strings.Repeat("港", 200), valid: true},
		{name: "201 multibyte characters", value: strings.Repeat("港", 201)},
		{name: "blank text", value: " \t"},
		{name: "embedded NUL", value: "Port\x00Name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := (entity.LogisticsSitePatch{Name: &tt.value}).Validate()
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, apperr.ErrValidation)
			var problem *apperr.Error
			require.ErrorAs(t, err, &problem)
			require.Equal(t, []apperr.FieldError{{Field: "name", Message: "must be nonblank text of at most 200 characters"}}, problem.Fields)
		})
	}
}
