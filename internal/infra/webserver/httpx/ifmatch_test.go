package httpx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestIfMatch(t *testing.T) {
	tests := []struct {
		name        string
		header      string
		wantVersion int64
		wantStatus  int // 0: no error
	}{
		{"a quoted version", `"7"`, 7, 0},
		{"missing", "", 0, http.StatusPreconditionRequired},
		{"unquoted", "7", 0, http.StatusPreconditionFailed},
		{"weak", `W/"7"`, 0, http.StatusPreconditionFailed},
		{"not a number", `"abc"`, 0, http.StatusPreconditionFailed},
		{"zero", `"0"`, 0, http.StatusPreconditionFailed},
		{"leading zero", `"07"`, 0, http.StatusPreconditionFailed},
		{"positive sign", `"+7"`, 0, http.StatusPreconditionFailed},
		{"a list", `"7", "8"`, 0, http.StatusPreconditionFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(context.Background(), http.MethodPatch, "/", nil)
			if tt.header != "" {
				r.Header.Set("If-Match", tt.header)
			}

			version, err := httpx.IfMatch(r)

			switch tt.wantStatus {
			case 0:
				require.NoError(t, err)
				assert.Equal(t, tt.wantVersion, version)
			case http.StatusPreconditionFailed:
				assert.ErrorIs(t, err, apperr.ErrPreconditionFailed)
			default:
				var httpErr *httpx.HTTPError
				require.ErrorAs(t, err, &httpErr)
				assert.Equal(t, tt.wantStatus, httpErr.Status)
				assert.Equal(t, "precondition.required", httpErr.Code)
			}
		})
	}
}
