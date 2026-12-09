package dto_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
)

// A null body is not an object: every route that reads one answers 400, as for any other top-level type.
func TestNullBodyIsMalformed(t *testing.T) {
	for _, tt := range []struct {
		name          string
		in            dto.In
		method, route string
		path          string
	}{
		{"create cargo", &dto.CreateCargoIn{}, http.MethodPost, "/cargoes", "/cargoes"},
		{"edit cargo", &dto.EditCargoIn{}, http.MethodPatch, "/cargoes/{id}", "/cargoes/" + vesselID},
		{"cancel cargo", &dto.CancelCargoIn{}, http.MethodPost, "/cargoes/{id}/cancel", "/cargoes/" + vesselID + "/cancel"},
		{"move vessel", &dto.MoveVesselIn{}, http.MethodPut, "/vessels/{id}/location", "/vessels/" + vesselID + "/location"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := parse(t, tt.in, tt.method, tt.route, tt.path, "null", "If-Match", `"1"`)
			var problem *httpx.HTTPError
			require.ErrorAs(t, err, &problem)
			assert.Equal(t, http.StatusBadRequest, problem.Status)
			assert.Equal(t, "request.malformed", problem.Code)
		})
	}
}

func TestCargoInputsKeepNestedLocationValidationStrict(t *testing.T) {
	for _, tt := range []struct {
		name, location, wantField string
	}{
		{"only a longitude", `{"longitude":2}`, "origin"},
		{"empty", `{}`, "origin"},
		{"unknown property", `{"facility_code":"NLRTM","notes":"unexpected"}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var create dto.CreateCargoIn
			createBody := fmt.Sprintf(`{"description":"Grain","weight_tonnes":1,"vessel_id":%q,"origin":%s,"destination":{"facility_code":"NLRTM"}}`, vesselID, tt.location)
			createErr := parse(t, &create, http.MethodPost, "/cargoes", "/cargoes", createBody)
			var edit dto.EditCargoIn
			editErr := parse(t, &edit, http.MethodPatch, "/cargoes/{id}", "/cargoes/"+vesselID, `{"origin":`+tt.location+`}`, "If-Match", `"1"`)

			for _, err := range []error{createErr, editErr} {
				if tt.wantField != "" {
					assert.Equal(t, []string{tt.wantField}, fieldsOf(t, err))
					continue
				}
				var problem *httpx.HTTPError
				require.ErrorAs(t, err, &problem)
				assert.Equal(t, http.StatusBadRequest, problem.Status)
				assert.Equal(t, "request.malformed", problem.Code)
			}
		})
	}
}

func TestCargoInputsNormalizeDescriptionAndValidateExactWeight(t *testing.T) {
	multibyte := strings.Repeat("船", 500)
	for _, tt := range []struct {
		name        string
		description string
		weight      string
		wantWeight  float64
		wantField   string
	}{
		{"empty description", "", "1", 0, "description"},
		{"whitespace description", "　 ", "1", 0, "description"},
		{"one character and minimum weight", " 船 ", "0.001", 0.001, ""},
		{"padded 500 characters and maximum weight", "　" + multibyte + " ", "999999999.999", 999999999.999, ""},
		{"501 characters", multibyte + "船", "1", 0, "description"},
		{"negative weight", "A", "-0.001", 0, "weight_tonnes"},
		{"zero weight", "A", "0", 0, "weight_tonnes"},
		{"overflow weight", "A", "1000000000", 0, "weight_tonnes"},
		{"excess decimals", "A", "1.0001", 0, "weight_tonnes"},
		{"exact exponent", "A", "1e-3", 0.001, ""},
		{"inexact exponent", "A", "11e-4", 0, "weight_tonnes"},
		{"quoted weight", "A", `"1"`, 0, "weight_tonnes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fields := fmt.Sprintf(`"description":%q,"weight_tonnes":%s`, tt.description, tt.weight)
			var create dto.CreateCargoIn
			createBody := fmt.Sprintf(`{%s,"vessel_id":%q,"origin":{"latitude":0,"longitude":0},"destination":{"facility_code":"NLRTM"}}`, fields, vesselID)
			createErr := parse(t, &create, http.MethodPost, "/cargoes", "/cargoes", createBody)
			var edit dto.EditCargoIn
			editErr := parse(t, &edit, http.MethodPatch, "/cargoes/{id}", "/cargoes/"+vesselID, "{"+fields+"}", "If-Match", `"1"`)

			if tt.wantField != "" {
				assert.Equal(t, []string{tt.wantField}, fieldsOf(t, createErr), "create")
				assert.Equal(t, []string{tt.wantField}, fieldsOf(t, editErr), "edit")
				return
			}
			require.NoError(t, createErr)
			require.NoError(t, editErr)
			wantDescription := strings.TrimSpace(tt.description)
			booking, changes := create.Booking(), edit.Changes()
			assert.Equal(t, wantDescription, booking.Description)
			assert.Equal(t, tt.wantWeight, booking.WeightTonnes)
			require.NotNil(t, changes.Description)
			require.NotNil(t, changes.WeightTonnes)
			assert.Equal(t, wantDescription, *changes.Description)
			assert.Equal(t, tt.wantWeight, *changes.WeightTonnes)
		})
	}
}
