package dto_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/service"
	"github.com/mayckol/gofloat/pkg/apperr"
)

const vesselID = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

// parse runs in.Parse on a request routed by pattern, so the path parameters are set as in production.
func parse(t *testing.T, in dto.In, method, pattern, path, body string, header ...string) error {
	t.Helper()
	var err error
	router := chi.NewRouter()
	router.MethodFunc(method, pattern, func(_ http.ResponseWriter, r *http.Request) { err = in.Parse(r) })
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	router.ServeHTTP(httptest.NewRecorder(), req)
	return err
}

// fieldsOf lists the fields of a 422, or fails the test.
func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	var appErr *apperr.Error
	require.True(t, errors.As(err, &appErr), "want a 422, got %v", err)
	fields := make([]string, 0, len(appErr.Fields))
	for _, f := range appErr.Fields {
		fields = append(fields, f.Field)
	}
	return fields
}

func TestMoveVesselInChecksTheLocation(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantFields []string // nil: valid
	}{
		{"coordinates", `{"location":{"latitude":-23.960833,"longitude":-46.333333}}`, nil},
		{"a facility only", `{"location":{"facility_code":"BRSSZ"}}`, nil},
		{"both", `{"location":{"latitude":0,"longitude":0,"facility_code":"BRSSZ"}}`, nil},
		{"only latitude", `{"location":{"latitude":1}}`, []string{"location"}},
		{"an empty location", `{"location":{}}`, []string{"location"}},
		{"a null location", `{"location":null}`, []string{"location"}},
		{"no location", `{}`, []string{"location"}},
		{"a null body", `null`, []string{"location"}},
		{"a 7th decimal", `{"location":{"latitude":1.2345678,"longitude":1}}`, []string{"location.latitude"}},
		{"out of range", `{"location":{"latitude":91,"longitude":-181}}`, []string{"location.latitude", "location.longitude"}},
		{"a bad facility code", `{"location":{"facility_code":"x"}}`, []string{"location.facility_code"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var in dto.MoveVesselIn
			err := parse(t, &in, http.MethodPut, "/vessels/{id}/location", "/vessels/"+vesselID+"/location", tt.body)

			if tt.wantFields == nil {
				require.NoError(t, err)
				assert.Nil(t, in.Version, "If-Match is optional")
				return
			}
			assert.Equal(t, tt.wantFields, fieldsOf(t, err))
		})
	}
}

func TestMoveVesselInReadsIfMatchOnlyWhenSent(t *testing.T) {
	var in dto.MoveVesselIn
	err := parse(t, &in, http.MethodPut, "/vessels/{id}/location", "/vessels/"+vesselID+"/location",
		`{"location":{"facility_code":"BRSSZ"}}`, "If-Match", `"4"`)

	require.NoError(t, err)
	require.NotNil(t, in.Version)
	assert.Equal(t, int64(4), *in.Version)
	assert.Equal(t, uuid.MustParse(vesselID), in.VesselID())
}

func TestCreateVesselIn(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantFields []string
	}{
		{"name and capacity", `{"name":" Aurora ","capacity_tonnes":1500.125}`, nil},
		{"with a location", `{"name":"Aurora","capacity_tonnes":1,"location":{"facility_code":"NLRTM"}}`, nil},
		{"a null location", `{"name":"Aurora","capacity_tonnes":1,"location":null}`, nil},
		{"missing capacity, blank name", `{"name":"   "}`, []string{"capacity_tonnes", "name"}},
		{"capacity zero", `{"name":"A","capacity_tonnes":0}`, []string{"capacity_tonnes"}},
		{"capacity with 4 decimals", `{"name":"A","capacity_tonnes":1.0001}`, []string{"capacity_tonnes"}},
		{"a half location", `{"name":"A","capacity_tonnes":1,"location":{"longitude":3}}`, []string{"location"}},
		{"a name of 101 characters", `{"name":"` + strings.Repeat("a", 101) + `","capacity_tonnes":1}`, []string{"name"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var in dto.CreateVesselIn
			err := parse(t, &in, http.MethodPost, "/vessels", "/vessels", tt.body)

			if tt.wantFields == nil {
				require.NoError(t, err)
				return
			}
			assert.Equal(t, tt.wantFields, fieldsOf(t, err))
		})
	}
}

func TestCreateVesselInTrimsTheName(t *testing.T) {
	var in dto.CreateVesselIn
	require.NoError(t, parse(t, &in, http.MethodPost, "/vessels", "/vessels", `{"name":"  Aurora ","capacity_tonnes":1}`))

	assert.Equal(t, "Aurora", in.TrimmedName())
	assert.Nil(t, in.LocationOrNil())
}

func TestAVesselCursorCarriesTheSortKeyOfTheLastVessel(t *testing.T) {
	last := entity.Vessel{ID: uuid.Must(uuid.NewV7()), CreatedAt: time.Date(2026, 12, 9, 10, 0, 0, 123456000, time.UTC)}
	page := dto.VesselList(service.VesselPage{Vessels: []entity.Vessel{{ID: uuid.New()}, last}, More: true})
	require.NotNil(t, page.NextCursor)

	var in dto.ListVesselsIn
	require.NoError(t, parse(t, &in, http.MethodGet, "/vessels", "/vessels?cursor="+*page.NextCursor+"&limit=5", ""))

	q := in.Query()
	assert.Equal(t, last.ID, q.AfterID)
	assert.True(t, last.CreatedAt.Equal(q.AfterCreatedAt))
	assert.Equal(t, 5, q.Limit)
}

func TestListVesselsInRefusesACursorItDidNotWrite(t *testing.T) {
	var in dto.ListVesselsIn
	err := parse(t, &in, http.MethodGet, "/vessels", "/vessels?cursor=bm9wZQ", "")

	assert.Equal(t, []string{"cursor"}, fieldsOf(t, err))
}
