package nginx

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	z "github.com/Oudwins/zog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// sampleRequestID stands in for $req_id. It has the characters a safe request id may hold.
const sampleRequestID = "req-1.A_b"

// errorPages lists the errors nginx answers itself. api makes the API answer the same problem,
// and is nil for the codes only nginx writes.
var errorPages = []struct {
	status     int
	code       string
	retryAfter bool
	api        func(http.ResponseWriter, *http.Request) error
}{
	{http.StatusForbidden, "auth.forbidden", false, failWith(apperr.ErrForbidden)},
	{http.StatusRequestEntityTooLarge, "request.too_large", false, readTooLargeBody},
	{http.StatusTooManyRequests, "request.rate_limited", true, nil},
	{http.StatusBadGateway, "upstream.unavailable", false, nil},
	{http.StatusServiceUnavailable, "server.unavailable", true, failWith(apperr.ErrUnavailable)},
	{http.StatusGatewayTimeout, "upstream.timeout", false, nil},
}

func failWith(err error) func(http.ResponseWriter, *http.Request) error {
	return func(http.ResponseWriter, *http.Request) error { return err }
}

type emptyBody struct{}

func (emptyBody) Schema() *z.StructSchema { return z.Struct(z.Shape{}) }

// readTooLargeBody decodes a body cut at one byte, the way a route with a body limit does.
func readTooLargeBody(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1)
	return handlers.Decode(r, &emptyBody{})
}

// apiProblem runs fn through handlers.Handle for a request whose id is sampleRequestID and returns the body it answers.
func apiProblem(t *testing.T, fn func(http.ResponseWriter, *http.Request) error) map[string]any {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/vessels", strings.NewReader(`{"name":"too long"}`))
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", sampleRequestID)

	handlers.Handle(fn).ServeHTTP(rec, req)

	return parseProblem(t, rec.Body.String())
}

// writeProblemBody is the body handlers.WriteProblem writes for status.
func writeProblemBody(t *testing.T, status int) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", sampleRequestID)
	handlers.WriteProblem(rec, status, "some.code", "Some detail.")
	return parseProblem(t, rec.Body.String())
}

func parseProblem(t *testing.T, body string) map[string]any {
	t.Helper()
	var problem map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &problem), "body is not one JSON object: %s", body)
	return problem
}

// errorPageLocations maps each status of an error_page directive to the header of its named location.
func errorPageLocations(t *testing.T, ds []directive) map[int]string {
	t.Helper()
	locations := map[int]string{}
	for _, d := range named(ds, "error_page") {
		target := d.Args[len(d.Args)-1]
		require.True(t, strings.HasPrefix(target, "@"), "error_page %v must point to a named location", d.Args)
		for _, arg := range d.Args[:len(d.Args)-1] {
			status, err := strconv.Atoi(arg)
			require.NoError(t, err, "error_page %v", d.Args)
			locations[status] = "location " + target
		}
	}
	return locations
}

// errorPageDirectives returns the directives of the location that answers status.
func errorPageDirectives(t *testing.T, status int) []directive {
	t.Helper()
	ds := loadDirectives(t)
	location, ok := errorPageLocations(t, ds)[status]
	require.True(t, ok, "no error_page for %d", status)
	return inBlock(ds, location)
}

// errorPageBody returns the body that the location of status returns, with $req_id replaced by sampleRequestID.
func errorPageBody(t *testing.T, status int) string {
	t.Helper()
	returns := named(errorPageDirectives(t, status), "return")
	require.Len(t, returns, 1, "the location of %d must have one return", status)
	require.Len(t, returns[0].Args, 2, "return of %d must have a status and a body", status)
	assert.Equal(t, strconv.Itoa(status), returns[0].Args[0], "the location of %d must return its own status", status)
	return strings.ReplaceAll(returns[0].Args[1], "$req_id", sampleRequestID)
}

func TestErrorPagesCoverExactlyTheStatusesNginxAnswers(t *testing.T) {
	var want []int
	for _, page := range errorPages {
		want = append(want, page.status)
	}

	got := slices.Sorted(maps.Keys(errorPageLocations(t, loadDirectives(t))))

	assert.Equal(t, want, got, "error_page statuses")
}

func TestErrorPageBodyHasTheShapeOfWriteProblem(t *testing.T) {
	for _, page := range errorPages {
		t.Run(strconv.Itoa(page.status), func(t *testing.T) {
			body := errorPageBody(t, page.status)

			got := parseProblem(t, body)

			assert.NotContains(t, body, "$", "the only variable a body may use is $req_id: no host, IP or port")
			assert.Equal(t, slices.Sorted(maps.Keys(writeProblemBody(t, page.status))), slices.Sorted(maps.Keys(got)), "keys")
			assert.Equal(t, "about:blank", got["type"])
			assert.Equal(t, http.StatusText(page.status), got["title"])
			assert.Equal(t, float64(page.status), got["status"], "status")
			assert.Equal(t, page.code, got["code"])
			assert.Equal(t, sampleRequestID, got["request_id"], "request_id must be $req_id, never the raw header")
			assert.NotEmpty(t, got["detail"])
		})
	}
}

func TestErrorPageBodyIsTheAPIsOwnProblemForTheCodesTheAPIWrites(t *testing.T) {
	for _, page := range errorPages {
		if page.api == nil {
			continue
		}
		t.Run(page.code, func(t *testing.T) {
			got := parseProblem(t, errorPageBody(t, page.status))

			assert.Equal(t, apiProblem(t, page.api), got)
		})
	}
}

func TestErrorPagesSendProblemJSONWithTheRequestIDAndRetryAfter(t *testing.T) {
	for _, page := range errorPages {
		t.Run(strconv.Itoa(page.status), func(t *testing.T) {
			ds := errorPageDirectives(t, page.status)

			wantHeaders := [][]string{{"X-Request-ID", "$req_id", "always"}}
			if page.retryAfter {
				wantHeaders = append(wantHeaders, []string{"Retry-After", "1", "always"})
			}

			assert.Equal(t, [][]string{{"application/problem+json"}}, argsOf(named(ds, "default_type")), "default_type")
			assert.ElementsMatch(t, wantHeaders, argsOf(named(ds, "add_header")), "add_header of the %d page", page.status)
		})
	}
}

func argsOf(ds []directive) [][]string {
	var args [][]string
	for _, d := range ds {
		args = append(args, d.Args)
	}
	return args
}
