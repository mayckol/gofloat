package webserver_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"
	"go.yaml.in/yaml/v3"

	"github.com/mayckol/gofloat/api"
	"github.com/mayckol/gofloat/internal/infra/webserver"
)

func TestDocsServesSwaggerUIWithTheSpecWithoutAKey(t *testing.T) {
	srv := webserver.New(testOptions(nil))
	res, _ := serve(srv, zapcore.InfoLevel, http.MethodGet, "/docs")

	require.Equal(t, http.StatusOK, res.Code)
	assert.Equal(t, "text/html; charset=utf-8", res.Header().Get("Content-Type"))
	page := res.Body.String()
	assert.Contains(t, page, `<script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui-bundle.js"`+"\n  integrity=\"sha384-")

	_, after, found := strings.Cut(page, "spec: ")
	require.True(t, found, "the page holds no spec")
	specJSON, _, found := strings.Cut(after, "});\n</script>")
	require.True(t, found, "the spec is not followed by the end of the script")
	assert.NotContains(t, specJSON, "</", "the spec could end the script element")
	var served, want any
	require.NoError(t, json.Unmarshal([]byte(specJSON), &served))
	require.NoError(t, yaml.Unmarshal(api.Spec, &want))
	wantJSON, err := json.Marshal(want)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(wantJSON, &want))
	assert.Equal(t, want, served, "the page serves api/openapi.yaml")
}
