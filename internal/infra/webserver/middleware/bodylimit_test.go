package middleware_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

func TestBodyLimitReadsTheLimitAndFailsOneByteOver(t *testing.T) {
	const limit = 16
	tests := []struct {
		name      string
		bodySize  int
		wantRead  int
		wantLimit bool
	}{
		{"exactly the limit", limit, limit, false},
		{"one byte over the limit", limit + 1, limit, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var read []byte
			var readErr error
			h := middleware.BodyLimit(limit)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				read, readErr = io.ReadAll(r.Body)
			}))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/vessels", bytes.NewReader(make([]byte, tt.bodySize)))

			h.ServeHTTP(httptest.NewRecorder(), req)

			assert.Len(t, read, tt.wantRead)
			if !tt.wantLimit {
				assert.NoError(t, readErr)
				return
			}
			var tooLarge *http.MaxBytesError
			if assert.True(t, errors.As(readErr, &tooLarge), "error is %v", readErr) {
				assert.EqualValues(t, limit, tooLarge.Limit)
			}
		})
	}
}
