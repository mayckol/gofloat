package webserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHealthcheckPassesOnlyWhenLivezAnswers200(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		wantErr bool
	}{
		{"livez answers 200", http.StatusOK, false},
		{"livez answers 503", http.StatusServiceUnavailable, true},
		{"livez answers 404", http.StatusNotFound, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Any other path answers 404, so a check that asks for another path fails the 200 row.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/livez" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(server.Close)

			err := Healthcheck(t.Context(), server.URL)

			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
