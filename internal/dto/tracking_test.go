package dto_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/dto"
	"github.com/mayckol/gofloat/internal/entity"
)

func TestCargoStatusIn(t *testing.T) {
	for _, tt := range []struct {
		body       string
		wantFields []string
	}{
		{`{"status":"in_transit"}`, nil},
		{`{"status":"pending"}`, nil},
		{`{"status":"cancelled"}`, []string{"status"}},
		{`{"status":"lost"}`, []string{"status"}},
		{`{}`, []string{"status"}},
	} {
		var in dto.CargoStatusIn
		err := parse(t, &in, http.MethodPatch, "/cargoes/{id}/status", "/cargoes/"+vesselID+"/status", tt.body, "If-Match", `"3"`)
		if tt.wantFields == nil {
			require.NoError(t, err, tt.body)
			assert.Equal(t, int64(3), in.Version)
			continue
		}
		assert.Equal(t, tt.wantFields, fieldsOf(t, err), tt.body)
	}
}

func TestReportTrackingIn(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		wantFields []string
	}{
		{"a facility", `{"location":{"facility_code":"NLRTM"}}`, nil},
		{"a correction", `{"location":{"latitude":1,"longitude":2},"corrects_id":"` + vesselID + `","note":"Wrong port"}`, nil},
		{"no location", `{"note":"Somewhere"}`, []string{"location"}},
		{"a correction without a note", `{"location":{"facility_code":"NLRTM"},"corrects_id":"` + vesselID + `"}`, []string{"note"}},
		{"a blank note", `{"location":{"facility_code":"NLRTM"},"note":"  "}`, []string{"note"}},
		{"an unknown visibility", `{"location":{"facility_code":"NLRTM"},"visibility":"public"}`, []string{"visibility"}},
		{"a bad corrects_id", `{"location":{"facility_code":"NLRTM"},"corrects_id":"x","note":"n"}`, []string{"corrects_id"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var in dto.ReportTrackingIn
			err := parse(t, &in, http.MethodPost, "/cargoes/{id}/tracking", "/cargoes/"+vesselID+"/tracking", tt.body)
			if tt.wantFields != nil {
				assert.Equal(t, tt.wantFields, fieldsOf(t, err))
				return
			}
			require.NoError(t, err)
			report := in.Report()
			assert.Equal(t, in.Location.Location(), report.Location)
			assert.Nil(t, report.Visibility)
		})
	}
	var in dto.ReportTrackingIn
	require.NoError(t, parse(t, &in, http.MethodPost, "/cargoes/{id}/tracking", "/cargoes/"+vesselID+"/tracking",
		`{"location":{"facility_code":"NLRTM"},"visibility":"customer"}`))
	assert.Equal(t, new(entity.VisibilityCustomer), in.Report().Visibility)
}

func TestListHistoryIn(t *testing.T) {
	var in dto.ListHistoryIn
	require.NoError(t, parse(t, &in, http.MethodGet, "/cargoes/{id}/tracking", "/cargoes/"+vesselID+"/tracking", ""))
	assert.Equal(t, 20, in.Query().Limit)
	assert.Equal(t, []string{"limit"}, fieldsOf(t, parse(t, &in, http.MethodGet, "/cargoes/{id}/tracking",
		"/cargoes/"+vesselID+"/tracking?limit=0", "")))
	assert.Equal(t, []string{"cursor"}, fieldsOf(t, parse(t, &in, http.MethodGet, "/cargoes/{id}/tracking",
		"/cargoes/"+vesselID+"/tracking?cursor=nope", "")))
	assert.Equal(t, []string{"id"}, fieldsOf(t, parse(t, &in, http.MethodGet, "/cargoes/{id}/tracking", "/cargoes/x/tracking", "")))
}
