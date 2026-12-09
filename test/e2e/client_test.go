//go:build e2e

// Package e2e_test drives the e2e stack (make docker-test-up) through nginx, with the demo keys of
// .env.example, and checks every response it gets against api/openapi.yaml.
package e2e_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/require"
)

// baseURL is nginx of the e2e stack.
var baseURL = cmp.Or(os.Getenv("E2E_BASE_URL"), "http://127.0.0.1:18080")

// The demo keys, by their .env.example name.
const (
	viewerKey     = "DEMO_VIEWER_API_KEY"
	trackerKey    = "DEMO_TRACKER_API_KEY"
	operatorKey   = "DEMO_OPERATOR_API_KEY"
	fleetAdminKey = "DEMO_FLEET_ADMIN_API_KEY"
)

// demoKeyLine matches a commented demo key line of .env.example: # DEMO_<ROLE>_API_KEY=<key>.
var demoKeyLine = regexp.MustCompile(`(?m)^# (DEMO_[A-Z_]+_API_KEY)=(\S+)$`)

var demoKeys = sync.OnceValues(func() (map[string]string, error) {
	src, err := os.ReadFile("../../.env.example")
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	for _, m := range demoKeyLine.FindAllStringSubmatch(string(src), -1) {
		keys[m[1]] = m[2]
	}
	return keys, nil
})

// specRouter finds the operation of a request in api/openapi.yaml, served at baseURL.
var specRouter = sync.OnceValues(func() (routers.Router, error) {
	doc, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		return nil, err
	}
	if err := doc.Validate(context.Background()); err != nil {
		return nil, err
	}
	doc.Servers = openapi3.Servers{{URL: baseURL + "/api/v1"}}
	return gorillamux.NewRouter(doc)
})

// client calls the API with one demo key.
type client struct {
	t   *testing.T
	key string
}

func clientWith(t *testing.T, name string) client {
	t.Helper()
	keys, err := demoKeys()
	require.NoError(t, err)
	require.NotEmpty(t, keys[name], "%s is not in .env.example", name)
	return client{t: t, key: keys[name]}
}

// response is one answer of the API. JSON is its body decoded, nil when it has none.
type response struct {
	Status int
	Header http.Header
	JSON   map[string]any
}

// Code is the problem code of an error answer.
func (r response) Code() any { return r.JSON["code"] }

// do sends one request. header holds name, value pairs, such as "If-Match", `"1"`. A 429 of the rate
// limit is waited out and sent again; every other answer must match the spec, or the test fails.
func (c client) do(method, path, body string, header ...string) response {
	c.t.Helper()
	for range 20 {
		req, err := http.NewRequestWithContext(c.t.Context(), method, baseURL+"/api/v1"+path, strings.NewReader(body))
		require.NoError(c.t, err)
		req.Header.Set("X-API-Key", c.key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(c.t, err)
		raw, err := io.ReadAll(res.Body)
		require.NoError(c.t, res.Body.Close())
		require.NoError(c.t, err)
		if res.StatusCode == http.StatusTooManyRequests {
			wait, _ := strconv.Atoi(res.Header.Get("Retry-After"))
			time.Sleep(time.Duration(max(wait, 1)) * time.Second)
			continue
		}
		c.matchesSpec(req, res, raw)
		out := response{Status: res.StatusCode, Header: res.Header}
		if len(raw) > 0 {
			require.NoError(c.t, json.Unmarshal(raw, &out.JSON), "%s %s: %s", method, path, raw)
		}
		return out
	}
	c.t.Fatalf("%s %s: still rate limited after 20 tries", method, path)
	return response{}
}

// matchesSpec fails the test when the answer is not one api/openapi.yaml documents for the operation.
func (c client) matchesSpec(req *http.Request, res *http.Response, body []byte) {
	c.t.Helper()
	router, err := specRouter()
	require.NoError(c.t, err)
	route, params, err := router.FindRoute(req)
	require.NoError(c.t, err, "%s %s is not in the spec", req.Method, req.URL.Path)
	err = openapi3filter.ValidateResponse(c.t.Context(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 res.StatusCode,
		Header:                 res.Header,
		Body:                   io.NopCloser(bytes.NewReader(body)),
		Options:                &openapi3filter.Options{IncludeResponseStatus: true},
	})
	require.NoError(c.t, err, "%s %s answered %d, not as the spec says: %s", req.Method, req.URL.Path, res.StatusCode, body)
}
