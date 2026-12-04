package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// A body that cannot be encoded must leave the response untouched, so Handle can still answer 500
// instead of a 2xx status followed by a problem body.
func TestJSONWritesNothingWhenTheBodyCannotBeEncoded(t *testing.T) {
	rec, _ := handle(t, context.Background(), func(w http.ResponseWriter, _ *http.Request) error {
		return handlers.JSON(w, http.StatusCreated, map[string]any{"bad": make(chan int)}, handlers.JSONOptions{Version: 3, Location: "/api/v1/vessels/42"})
	})

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "internal", problemBody(t, rec)["code"])
	assert.Empty(t, rec.Header().Get("ETag"))
	assert.Empty(t, rec.Header().Get("Location"))
}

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
