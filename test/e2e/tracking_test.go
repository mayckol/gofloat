//go:build e2e

package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A booking goes in transit, the vessel sails, a platform system reports, and the cargo arrives. The
// owner reads the customer view of its history and the platform the raw one; every answer is checked
// against the OpenAPI contract by the client.
func TestCargoHistoryThroughNginx(t *testing.T) {
	fleet := clientWith(t, fleetAdminKey)
	operator := clientWith(t, operatorKey)
	tracker := clientWith(t, trackerKey)
	vessel := fleet.do(http.MethodPost, "/vessels", fmt.Sprintf(
		`{"name":%q,"capacity_tonnes":10,"location":{"facility_code":"NLRTM"}}`, uniqueName("Tracking E2E")))
	require.Equal(t, http.StatusCreated, vessel.Status, vessel.JSON)
	booked := operator.do(http.MethodPost, "/cargoes", fmt.Sprintf(`{"description":"Coffee","weight_tonnes":1,
		"vessel_id":%q,"origin":{"facility_code":"NLRTM"},"destination":{"facility_code":"SGSIN"}}`, vessel.JSON["id"]))
	require.Equal(t, http.StatusCreated, booked.Status, booked.JSON)
	path := strings.TrimPrefix(booked.Header.Get("Location"), "/api/v1")

	stale := operator.do(http.MethodPatch, path+"/status", `{"status":"delivered"}`, "If-Match", `"1"`)
	assert.Equal(t, http.StatusConflict, stale.Status, stale.JSON)
	assert.Equal(t, "cargo.invalid_transition", stale.Code())
	left := operator.do(http.MethodPatch, path+"/status", `{"status":"in_transit"}`, "If-Match", `"1"`)
	require.Equal(t, http.StatusOK, left.Status, left.JSON)
	assert.Equal(t, `"2"`, left.Header.Get("ETag"))

	sailed := fleet.do(http.MethodPut, "/vessels/"+vessel.JSON["id"].(string)+"/location", `{"location":{"latitude":10,"longitude":80}}`)
	require.Equal(t, http.StatusOK, sailed.Status, sailed.JSON)
	report := tracker.do(http.MethodPost, path+"/tracking", `{"location":{"latitude":10,"longitude":80},"note":"Passed the strait"}`)
	require.Equal(t, http.StatusCreated, report.Status, report.JSON)
	assert.Equal(t, "internal", report.JSON["visibility"])
	arrived := fleet.do(http.MethodPut, "/vessels/"+vessel.JSON["id"].(string)+"/location", `{"location":{"facility_code":"SGSIN"}}`)
	require.Equal(t, http.StatusOK, arrived.Status, arrived.JSON)
	delivered := tracker.do(http.MethodPatch, path+"/status", `{"status":"delivered"}`, "If-Match", `"2"`)
	require.Equal(t, http.StatusOK, delivered.Status, delivered.JSON)
	closed := operator.do(http.MethodPost, path+"/tracking", `{"location":{"facility_code":"SGSIN"}}`)
	assert.Equal(t, http.StatusConflict, closed.Status, closed.JSON)
	assert.Equal(t, "tracking.cargo_closed", closed.Code())

	raw := tracker.do(http.MethodGet, path+"/tracking?limit=100", "")
	require.Equal(t, http.StatusOK, raw.Status, raw.JSON)
	assert.Equal(t, []string{"created", "status_change", "vessel_position", "manual", "vessel_position", "status_change"},
		historySources(raw.JSON))
	view := operator.do(http.MethodGet, path+"/tracking?limit=100", "")
	require.Equal(t, http.StatusOK, view.Status, view.JSON)
	assert.Equal(t, []string{"created", "status_change", "departure", "arrival", "status_change"}, historySources(view.JSON))
	for _, item := range view.JSON["data"].([]any) {
		fields := item.(map[string]any)
		assert.NotContains(t, fields, "created_by")
		if location, ok := fields["location"].(map[string]any); ok {
			assert.NotContains(t, location, "latitude", "the customer view has no coordinates")
		}
	}
}

func historySources(page map[string]any) []string {
	var out []string
	for _, item := range page["data"].([]any) {
		out = append(out, item.(map[string]any)["source"].(string))
	}
	return out
}
