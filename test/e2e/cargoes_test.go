//go:build e2e

package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCargoBookingCancellationAndRebookingThroughNginx(t *testing.T) {
	fleet := clientWith(t, fleetAdminKey)
	operator := clientWith(t, operatorKey)
	vessel := fleet.do(http.MethodPost, "/vessels", fmt.Sprintf(`{"name":%q,"capacity_tonnes":10}`, uniqueName("Cargo E2E")))
	require.Equal(t, http.StatusCreated, vessel.Status, vessel.JSON)
	facility := operator.do(http.MethodGet, "/facilities/BRSSZ", "")
	require.Equal(t, http.StatusOK, facility.Status, facility.JSON)
	body := fmt.Sprintf(`{
		"description":"  Electronics  ","weight_tonnes":10,"vessel_id":%q,
		"origin":{"latitude":12.345678,"longitude":-98.765432},"destination":{"facility_code":"BRSSZ"}
	}`, vessel.JSON["id"])

	booked := operator.do(http.MethodPost, "/cargoes", body)
	require.Equal(t, http.StatusCreated, booked.Status, booked.JSON)
	id, err := uuid.Parse(booked.JSON["id"].(string))
	require.NoError(t, err)
	assert.Equal(t, uuid.Version(7), id.Version())
	location := booked.Header.Get("Location")
	require.Equal(t, "/api/v1/cargoes/"+id.String(), location)
	path := strings.TrimPrefix(location, "/api/v1")
	assert.Equal(t, `"1"`, booked.Header.Get("ETag"))
	assert.Equal(t, float64(1), booked.JSON["version"])
	assert.Equal(t, "Electronics", booked.JSON["description"])
	assert.Equal(t, "pending", booked.JSON["status"])
	assert.Equal(t, "019af0d0-0000-7000-8000-000000000003", booked.JSON["owner_client_id"])
	assert.Equal(t, booked.JSON["owner_client_id"], booked.JSON["created_by"])
	assert.Equal(t, map[string]any{"latitude": 12.345678, "longitude": -98.765432, "facility_code": nil}, booked.JSON["origin"])
	assert.Equal(t, map[string]any{
		"latitude": facility.JSON["latitude"], "longitude": facility.JSON["longitude"], "facility_code": "BRSSZ",
	}, booked.JSON["destination"])
	for _, field := range []string{"created_at", "updated_at"} {
		stamp := booked.JSON[field].(string)
		_, err := time.Parse(time.RFC3339, stamp)
		require.NoError(t, err, field)
		assert.True(t, strings.HasSuffix(stamp, "Z"), "%s = %s", field, stamp)
	}

	fetched := operator.do(http.MethodGet, path, "")
	assert.Equal(t, http.StatusOK, fetched.Status, fetched.JSON)
	assert.Equal(t, booked.JSON, fetched.JSON)
	assert.Equal(t, `"1"`, fetched.Header.Get("ETag"))
	full := operator.do(http.MethodPost, "/cargoes", body)
	assert.Equal(t, http.StatusUnprocessableEntity, full.Status, full.JSON)
	assert.Equal(t, "vessel.over_capacity", full.Code())

	withReason := operator.do(http.MethodPost, path+"/cancel", `{"reason":""}`, "If-Match", `"1"`)
	assert.Equal(t, http.StatusBadRequest, withReason.Status, withReason.JSON)
	assert.Equal(t, "request.malformed", withReason.Code())

	cancelled := operator.do(http.MethodPost, path+"/cancel", "", "If-Match", `"1"`, "Connection", "close")
	require.Equal(t, http.StatusOK, cancelled.Status, cancelled.JSON)
	assert.Equal(t, `"2"`, cancelled.Header.Get("ETag"))
	assert.Equal(t, "cancelled", cancelled.JSON["status"])
	assert.Equal(t, booked.JSON["origin"], cancelled.JSON["origin"])
	assert.Equal(t, booked.JSON["destination"], cancelled.JSON["destination"])
	rebooked := operator.do(http.MethodPost, "/cargoes", body, "Connection", "close")
	require.Equal(t, http.StatusCreated, rebooked.Status, rebooked.JSON)
	assert.NotEqual(t, booked.JSON["id"], rebooked.JSON["id"])
	assert.Equal(t, float64(10), rebooked.JSON["weight_tonnes"])
}
