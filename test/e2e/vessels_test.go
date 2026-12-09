//go:build e2e

package e2e_test

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Demo Aurora of seed 003, at DEMO-WH01, the demo operator's private warehouse.
const demoAurora = "/vessels/019af0d0-0000-7000-8000-000000000101"

// uniqueName keeps reruns against the same stack from clashing on vessel names.
func uniqueName(name string) string {
	return fmt.Sprintf("%s %d", name, time.Now().UnixNano())
}

// listed reports whether the vessel id is in the list at query, walking every page.
func listed(c client, query, id string) bool {
	c.t.Helper()
	cursor := ""
	for {
		page := c.do(http.MethodGet, "/vessels?limit=100"+query+"&cursor="+url.QueryEscape(cursor), "")
		require.Equal(c.t, http.StatusOK, page.Status)
		for _, item := range page.JSON["data"].([]any) {
			if item.(map[string]any)["id"] == id {
				return true
			}
		}
		next, more := page.JSON["next_cursor"].(string)
		if !more {
			return false
		}
		cursor = next
	}
}

func TestVesselLifecycleThroughNginx(t *testing.T) {
	admin := clientWith(t, fleetAdminKey)
	tracker := clientWith(t, trackerKey)
	name := uniqueName("E2E Aurora")
	santos := admin.do(http.MethodGet, "/facilities/BRSSZ", "")
	require.Equal(t, http.StatusOK, santos.Status)

	created := admin.do(http.MethodPost, "/vessels", `{"name":"`+name+`","capacity_tonnes":1200.5,"location":{"facility_code":"BRSSZ"}}`)
	require.Equal(t, http.StatusCreated, created.Status, created.JSON)
	id := created.JSON["id"].(string)
	path := "/vessels/" + id
	assert.Equal(t, "/api/v1"+path, created.Header.Get("Location"))
	assert.Equal(t, `"1"`, created.Header.Get("ETag"))
	assert.Equal(t, map[string]any{
		"latitude": santos.JSON["latitude"], "longitude": santos.JSON["longitude"], "facility_code": "BRSSZ",
	}, created.JSON["location"], "a facility-only location takes the facility's coordinates")

	t.Run("edits need the current If-Match", func(t *testing.T) {
		missing := admin.do(http.MethodPatch, path, `{"capacity_tonnes":1300}`)
		stale := admin.do(http.MethodPatch, path, `{"capacity_tonnes":1300}`, "If-Match", `"9"`)
		edited := admin.do(http.MethodPatch, path, `{"capacity_tonnes":1300}`, "If-Match", `"1"`)

		assert.Equal(t, http.StatusPreconditionRequired, missing.Status)
		assert.Equal(t, http.StatusPreconditionFailed, stale.Status)
		require.Equal(t, http.StatusOK, edited.Status, edited.JSON)
		assert.Equal(t, `"2"`, edited.Header.Get("ETag"))
	})

	t.Run("moves", func(t *testing.T) {
		moved := tracker.do(http.MethodPut, path+"/location", `{"location":{"latitude":-20.5,"longitude":-40.25}}`)
		repeated := tracker.do(http.MethodPut, path+"/location", `{"location":{"latitude":-20.5,"longitude":-40.25}}`)
		unknown := tracker.do(http.MethodPut, path+"/location", `{"location":{"facility_code":"ZZZZZ"}}`)

		require.Equal(t, http.StatusOK, moved.Status, moved.JSON)
		assert.Equal(t, `"3"`, moved.Header.Get("ETag"))
		assert.Equal(t, `"3"`, repeated.Header.Get("ETag"), "the same report again changes nothing")
		assert.Equal(t, http.StatusUnprocessableEntity, unknown.Status)
		assert.Equal(t, "location.facility_not_found", unknown.Code())
	})

	t.Run("delete is soft and frees the name", func(t *testing.T) {
		deleted := admin.do(http.MethodDelete, path, "", "If-Match", `"3"`)
		require.Equal(t, http.StatusNoContent, deleted.Status, deleted.JSON)
		replayed := admin.do(http.MethodDelete, path, "", "If-Match", `"3"`)
		read := admin.do(http.MethodGet, path, "")
		refused := tracker.do(http.MethodPut, path+"/location", `{"location":{"facility_code":"NLRTM"}}`)
		again := admin.do(http.MethodPost, "/vessels", `{"name":"`+name+`","capacity_tonnes":10}`)

		assert.Equal(t, http.StatusNoContent, replayed.Status, "the same DELETE re-sent")
		require.Equal(t, http.StatusOK, read.Status)
		assert.NotNil(t, read.JSON["deleted_at"])
		assert.False(t, listed(admin, "", id), "hidden from the list")
		assert.True(t, listed(admin, "&include_deleted=true", id))
		assert.Equal(t, http.StatusConflict, refused.Status)
		assert.Equal(t, "vessel.deleted", refused.Code())
		assert.Equal(t, http.StatusCreated, again.Status, "the name is free again: %v", again.JSON)
	})
}

func TestEachKeySeesItsOwnViewOfALocation(t *testing.T) {
	tests := []struct {
		key  string
		want map[string]any
	}{
		{viewerKey, map[string]any{"facility_code": nil}},
		{operatorKey, map[string]any{"facility_code": "DEMO-WH01"}},
		{fleetAdminKey, map[string]any{"latitude": 51.885, "longitude": 4.286, "facility_code": "DEMO-WH01"}},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			read := clientWith(t, tt.key).do(http.MethodGet, demoAurora, "")

			require.Equal(t, http.StatusOK, read.Status, read.JSON)
			assert.Equal(t, tt.want, read.JSON["location"])
		})
	}
}

func TestAViewerMayNotChangeVessels(t *testing.T) {
	viewer := clientWith(t, viewerKey)

	created := viewer.do(http.MethodPost, "/vessels", `{"name":"`+uniqueName("E2E Viewer")+`","capacity_tonnes":1}`)
	moved := viewer.do(http.MethodPut, demoAurora+"/location", `{"location":{"facility_code":"NLRTM"}}`)

	assert.Equal(t, http.StatusForbidden, created.Status)
	assert.Equal(t, http.StatusForbidden, moved.Status)
}
