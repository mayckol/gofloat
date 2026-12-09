//go:build e2e

package e2e_test

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ten copies of one booking with one key, sent at once through nginx to both replicas, book one cargo:
// every answer is that cargo or a 409 asking to retry.
func TestParallelRetriesWithOneKeyBookOneCargoThroughNginx(t *testing.T) {
	fleet := clientWith(t, fleetAdminKey)
	operator := clientWith(t, operatorKey)
	vessel := fleet.do(http.MethodPost, "/vessels", fmt.Sprintf(`{"name":%q,"capacity_tonnes":10}`, uniqueName("Idempotency E2E")))
	require.Equal(t, http.StatusCreated, vessel.Status, vessel.JSON)
	body := fmt.Sprintf(`{"description":"Rice","weight_tonnes":1,"vessel_id":%q,
		"origin":{"facility_code":"NLRTM"},"destination":{"facility_code":"SGSIN"}}`, vessel.JSON["id"])
	key := uuid.NewString()

	replies := make([]response, 10)
	var requests sync.WaitGroup
	for i := range replies {
		requests.Go(func() { replies[i] = operator.do(http.MethodPost, "/cargoes", body, "Idempotency-Key", key) })
	}
	requests.Wait()

	ids := map[any]bool{}
	for _, reply := range replies {
		switch reply.Status {
		case http.StatusCreated:
			ids[reply.JSON["id"]] = true
		case http.StatusConflict:
			assert.Equal(t, "idempotency.in_progress", reply.Code())
			assert.Equal(t, "1", reply.Header.Get("Retry-After"))
		default:
			t.Errorf("unexpected answer %d: %v", reply.Status, reply.JSON)
		}
	}
	assert.Len(t, ids, 1, "every success is the same cargo")
	list := operator.do(http.MethodGet, fmt.Sprintf("/cargoes?vessel_id=%s", vessel.JSON["id"]), "")
	require.Equal(t, http.StatusOK, list.Status, list.JSON)
	assert.Len(t, list.JSON["data"], 1, "one cargo was booked")

	ignored := fleet.do(http.MethodPost, "/vessels", fmt.Sprintf(`{"name":%q,"capacity_tonnes":10}`, vessel.JSON["name"]),
		"Idempotency-Key", key)
	assert.Equal(t, http.StatusConflict, ignored.Status, "vessel creation ignores the key")
	assert.Equal(t, "vessel.name_taken", ignored.Code())
}
