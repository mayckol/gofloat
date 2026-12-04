package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

func TestJSON(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		opts         handlers.JSONOptions
		wantETag     string
		wantLocation string
	}{
		{
			name:         "version and location",
			status:       http.StatusCreated,
			opts:         handlers.JSONOptions{Version: 3, Location: "/api/v1/vessels/42"},
			wantETag:     `"3"`,
			wantLocation: "/api/v1/vessels/42",
		},
		{
			name:   "no options",
			status: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()

			err := handlers.JSON(rec, tt.status, map[string]string{"id": "42"}, tt.opts)

			require.NoError(t, err)
			res := rec.Result()
			// The recorder snapshots headers at WriteHeader, so a header set
			// afterwards would be missing here, as with a real server.
			assert.Equal(t, tt.status, res.StatusCode)
			assert.Equal(t, "application/json", res.Header.Get("Content-Type"))
			assert.Equal(t, tt.wantETag, res.Header.Get("ETag"))
			assert.Equal(t, tt.wantLocation, res.Header.Get("Location"))
			assert.JSONEq(t, `{"id":"42"}`, rec.Body.String())
		})
	}
}
