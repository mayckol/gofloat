package api

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// spec holds the openapi.yaml fields these tests read.
type spec struct {
	Security   []map[string][]string           `yaml:"security"`
	Paths      map[string]map[string]yaml.Node `yaml:"paths"`
	Components struct {
		SecuritySchemes map[string]securityScheme `yaml:"securitySchemes"`
		Responses       map[string]response       `yaml:"responses"`
	} `yaml:"components"`
}

type securityScheme struct {
	Type string `yaml:"type"`
	In   string `yaml:"in"`
	Name string `yaml:"name"`
}

type response struct {
	Ref         string         `yaml:"$ref"`
	Description string         `yaml:"description"`
	Headers     map[string]any `yaml:"headers"`
	Content     map[string]any `yaml:"content"`
}

type operation struct {
	Description string              `yaml:"description"`
	Responses   map[string]response `yaml:"responses"`
}

// httpMethods are the keys of a path item that hold an operation; the others (parameters, summary...) do not.
var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

func loadYAML(t *testing.T, path string, out any) {
	t.Helper()
	src, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(src, out), path)
}

// operationsWithoutAuthResponses names every operation that does not document 401 or 403,
// as "METHOD /path: no 403", sorted.
func operationsWithoutAuthResponses(t *testing.T, s spec) []string {
	t.Helper()
	var missing []string
	for path, item := range s.Paths {
		for method, node := range item {
			if !slices.Contains(httpMethods, method) {
				continue
			}
			var op operation
			require.NoError(t, node.Decode(&op), "%s %s", method, path)
			for _, status := range []string{"401", "403"} {
				if _, ok := op.Responses[status]; !ok {
					missing = append(missing, fmt.Sprintf("%s %s: no %s", strings.ToUpper(method), path, status))
				}
			}
		}
	}
	sort.Strings(missing)
	return missing
}

func TestTheSpecRequiresAnAPIKeyHeaderOnEveryOperation(t *testing.T) {
	var s spec
	loadYAML(t, "openapi.yaml", &s)

	assert.Equal(t, securityScheme{Type: "apiKey", In: "header", Name: "X-API-Key"}, s.Components.SecuritySchemes["ApiKey"])
	assert.Equal(t, []map[string][]string{{"ApiKey": {}}}, s.Security, "top-level security must require ApiKey")

	unauthorized := s.Components.Responses["Unauthorized"]
	assert.Contains(t, unauthorized.Headers, "WWW-Authenticate", "the 401 response must document WWW-Authenticate")
	assert.Contains(t, unauthorized.Content, "application/problem+json")
	assert.Contains(t, s.Components.Responses["Forbidden"].Content, "application/problem+json")

	assert.Empty(t, operationsWithoutAuthResponses(t, s), "every operation must answer 401 and 403")
}

func TestAnOperationWithoutA401OrA403IsNamed(t *testing.T) {
	fixture := `
paths:
  /vessels:
    parameters: []
    get:
      responses:
        "200": {description: ok}
        "401": {$ref: "#/components/responses/Unauthorized"}
        "403": {$ref: "#/components/responses/Forbidden"}
    post:
      responses:
        "201": {description: created}
        "401": {$ref: "#/components/responses/Unauthorized"}
  /cargoes/{id}:
    delete:
      responses:
        "204": {description: deleted}
        "403": {$ref: "#/components/responses/Forbidden"}
`
	var s spec
	require.NoError(t, yaml.Unmarshal([]byte(fixture), &s))

	want := []string{"DELETE /cargoes/{id}: no 401", "POST /vessels: no 403"}
	assert.Equal(t, want, operationsWithoutAuthResponses(t, s))
}

// refPattern matches a $ref to a component of this file.
var refPattern = regexp.MustCompile(`\$ref: "#/components/([A-Za-z]+)/([A-Za-z]+)"`)

func TestEveryRefNamesAComponentOfTheSpec(t *testing.T) {
	src, err := os.ReadFile("openapi.yaml")
	require.NoError(t, err)
	var doc struct {
		Components map[string]map[string]any `yaml:"components"`
	}
	require.NoError(t, yaml.Unmarshal(src, &doc))

	var dangling []string
	for _, ref := range refPattern.FindAllStringSubmatch(string(src), -1) {
		if _, ok := doc.Components[ref[1]][ref[2]]; !ok {
			dangling = append(dangling, ref[1]+"/"+ref[2])
		}
	}
	assert.Empty(t, dangling, "$refs to no component")
	assert.NotEmpty(t, refPattern.FindAllString(string(src), -1), "the pattern finds the refs")
}

func loadOpenAPI(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile("openapi.yaml")
	require.NoError(t, err)
	return doc
}

func TestCargoSuccessContract(t *testing.T) {
	doc := loadOpenAPI(t)
	require.NoError(t, doc.Validate(t.Context()))
	paths := doc.Paths
	collection := paths.Find("/cargoes")
	item := paths.Find("/cargoes/{id}")
	cancel := paths.Find("/cargoes/{id}/cancel")
	require.NotNil(t, collection)
	require.NotNil(t, item)
	require.NotNil(t, cancel)

	for _, tt := range []struct {
		name        string
		op          *openapi3.Operation
		status      int
		permission  string
		headers     []string
		conditional bool
	}{
		{name: "create", op: collection.Post, status: 201, permission: "cargoes:write", headers: []string{"ETag", "Location"}},
		{name: "list", op: collection.Get, status: 200, permission: "cargoes:read"},
		{name: "get", op: item.Get, status: 200, permission: "cargoes:read", headers: []string{"ETag"}},
		{name: "edit", op: item.Patch, status: 200, permission: "cargoes:write", headers: []string{"ETag"}, conditional: true},
		{name: "cancel", op: cancel.Post, status: 200, permission: "cargoes:write", headers: []string{"ETag"}, conditional: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.NotNil(t, tt.op)
			assert.Contains(t, tt.op.Description, tt.permission)
			answer := tt.op.Responses.Status(tt.status)
			require.NotNil(t, answer, "missing success response %d", tt.status)
			assert.Contains(t, answer.Value.Content, "application/json")
			for _, name := range tt.headers {
				require.Contains(t, answer.Value.Headers, name)
				assert.True(t, answer.Value.Headers[name].Value.Required, "%s must be sent on success", name)
			}
			if tt.conditional {
				match := tt.op.Parameters.GetByInAndName("header", "If-Match")
				require.NotNil(t, match, "If-Match must be documented")
				assert.True(t, match.Required, "If-Match must be required")
			}
		})
	}
}

func TestCargoListPaginationContract(t *testing.T) {
	doc := loadOpenAPI(t)
	params := doc.Paths.Find("/cargoes").Get.Parameters
	for _, name := range []string{"status", "vessel_id", "limit", "cursor"} {
		param := params.GetByInAndName("query", name)
		require.NotNil(t, param, "missing list parameter %s", name)
		assert.False(t, param.Required, "list parameter %s must be optional", name)
	}
	limit := params.GetByInAndName("query", "limit").Schema.Value
	assert.EqualValues(t, 20, limit.Default)
	assert.NoError(t, limit.VisitJSON(100), "maximum page size must be accepted")
	assert.Error(t, limit.VisitJSON(101), "oversized pages must be rejected")
}

func TestCargoRequestExamples(t *testing.T) {
	doc := loadOpenAPI(t)
	create := doc.Paths.Find("/cargoes").Post.RequestBody.Value.Content.Get("application/json").Schema.Value
	edit := doc.Paths.Find("/cargoes/{id}").Patch.RequestBody.Value.Content.Get("application/json").Schema.Value
	cancel := doc.Paths.Find("/cargoes/{id}/cancel").Post.RequestBody.Value
	assert.False(t, cancel.Required, "cancellation must accept a request without a body")
	cancelSchema := cancel.Content.Get("application/json").Schema.Value

	for _, tt := range []struct {
		name   string
		schema *openapi3.Schema
		body   string
		valid  bool
	}{
		{"book door to facility", create, `{"description":"Steel","weight_tonnes":999999999.999,
			"vessel_id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",
			"origin":{"latitude":-90,"longitude":180},"destination":{"facility_code":"NLRTM"}}`, true},
		{"book with no destination", create, `{"description":"Steel","weight_tonnes":6,
			"vessel_id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b","origin":{"facility_code":"NLRTM"}}`, false},
		{"edit with both location forms", edit, `{"destination":{"facility_code":"NLRTM","latitude":51.912345,"longitude":4}}`, true},
		{"facility with half a coordinate pair", edit, `{"origin":{"facility_code":"NLRTM","latitude":51}}`, false},
		{"empty endpoint", edit, `{"destination":{}}`, false},
		{"null endpoint", edit, `{"origin":null}`, false},
		{"client-selected status", edit, `{"status":"cancelled"}`, false},
		{"client-selected owner", edit, `{"owner_client_id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"}`, false},
		{"cancel with empty object", cancelSchema, `{}`, true},
		{"cancel with note", cancelSchema, `{"note":""}`, false},
		{"cancel with reason", cancelSchema, `{"reason":""}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body any
			require.NoError(t, json.Unmarshal([]byte(tt.body), &body))
			err := tt.schema.VisitJSON(body)
			if tt.valid {
				require.NoError(t, err, "published schema rejects %s", tt.body)
				return
			}
			assert.Error(t, err, "published schema accepts %s", tt.body)
		})
	}
}

func TestCargoResponseExamples(t *testing.T) {
	doc := loadOpenAPI(t)
	create := doc.Paths.Find("/cargoes").Post.Responses.Status(201).Value.Content.Get("application/json").Schema.Value
	list := doc.Paths.Find("/cargoes").Get.Responses.Status(200).Value.Content.Get("application/json").Schema.Value
	cargo := `{
		"id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b","description":"Steel","weight_tonnes":6,"status":"pending",
		"vessel_id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c",
		"origin":{"latitude":51.912345,"longitude":4,"facility_code":null},
		"destination":{"latitude":52,"longitude":5,"facility_code":"NLRTM"},
		"owner_client_id":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d","version":1,
		"created_at":"2026-12-09T12:30:45.123456Z","updated_at":"2026-12-09T12:30:45.123456Z",
		"created_by":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d","updated_by":"0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5d"
	}`
	for _, tt := range []struct {
		name   string
		schema *openapi3.Schema
		body   string
	}{
		{"bare booking", create, cargo},
		{"final page with cancelled cargo", list, `{"data":[` + strings.Replace(cargo, `"pending"`, `"cancelled"`, 1) + `],"next_cursor":null}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var body any
			require.NoError(t, json.Unmarshal([]byte(tt.body), &body))
			assert.NoError(t, tt.schema.VisitJSON(body), "published schema rejects %s", tt.body)
		})
	}
}

func TestCargoAndVesselProblemContract(t *testing.T) {
	var s spec
	loadYAML(t, "openapi.yaml", &s)

	for _, tt := range []struct {
		method, path, status string
		codes                []string
	}{
		{"post", "/cargoes", "422", []string{"cargo.vessel_not_found", "vessel.deleted", "vessel.over_capacity", "location.facility_not_found", "location.facility_inactive"}},
		{"get", "/cargoes/{id}", "404", []string{"cargo.not_found"}},
		{"patch", "/cargoes/{id}", "409", []string{"cargo.not_editable"}},
		{"patch", "/cargoes/{id}", "412", []string{"precondition.failed"}},
		{"patch", "/cargoes/{id}", "422", []string{"cargo.vessel_not_found", "vessel.deleted", "vessel.over_capacity", "location.facility_not_found", "location.facility_inactive"}},
		{"patch", "/cargoes/{id}", "428", []string{"precondition.required"}},
		{"post", "/cargoes/{id}/cancel", "400", []string{"request.malformed"}},
		{"post", "/cargoes/{id}/cancel", "409", []string{"cargo.invalid_transition"}},
		{"post", "/cargoes/{id}/cancel", "412", []string{"precondition.failed"}},
		{"post", "/cargoes/{id}/cancel", "428", []string{"precondition.required"}},
		{"patch", "/vessels/{id}", "422", []string{"vessel.capacity_below_load"}},
		{"delete", "/vessels/{id}", "409", []string{"vessel.has_active_cargo"}},
	} {
		t.Run(strings.Join([]string{tt.method, tt.path, tt.status}, " "), func(t *testing.T) {
			node := s.Paths[tt.path][tt.method]
			var op operation
			require.NoError(t, node.Decode(&op))
			require.Contains(t, op.Responses, tt.status)
			answer := op.Responses[tt.status]
			if answer.Ref != "" {
				answer = s.Components.Responses[strings.TrimPrefix(answer.Ref, "#/components/responses/")]
			}
			assert.Contains(t, answer.Content, "application/problem+json")
			for _, code := range tt.codes {
				assert.Regexp(t, `\b`+regexp.QuoteMeta(code)+`\b`, answer.Description)
			}
		})
	}
}

func TestCargoCancellationReleaseContract(t *testing.T) {
	for _, tt := range []struct {
		file, start, end string
	}{
		{"../docs/requirements.md", "| FR-34 |", "\n"},
		{"../docs/use-cases.md", "## UC-13 ", "## UC-14 "},
		{"../docs/entities.md", "## Cargo\n", "## TrackingEntry"},
		{"../docs/decisions.md", "### D-0016 ", "### Cargo writes"},
		{"../docs/roadmap.md", "- [x] `POST /cargoes/{id}/cancel`", "\n"},
		{"openapi.yaml", "operationId: cancelCargo", "tags: [Cargoes]"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			src, err := os.ReadFile(tt.file)
			require.NoError(t, err)
			_, tail, found := strings.Cut(string(src), tt.start)
			require.True(t, found, "missing contract section %q", tt.start)
			section, _, found := strings.Cut(tail, tt.end)
			require.True(t, found, "missing end of contract section %q", tt.end)
			section = strings.Join(strings.Fields(section), " ")
			assert.Regexp(t, `Wave 2\.2 accepts no (client-supplied )?cancellation reason`, section)
			assert.NotRegexp(t, "(?i)optional `?(note|reason)`?", section)
			assert.Contains(t, section, "Wave 2.3 adds the cancellation tracking entry and outbox row")
		})
	}

	roadmap, err := os.ReadFile("../docs/roadmap.md")
	require.NoError(t, err)
	_, wave, found := strings.Cut(string(roadmap), "### Wave 2.3:")
	require.True(t, found, "missing Wave 2.3")
	wave, _, found = strings.Cut(wave, "### Wave 2.4:")
	require.True(t, found, "missing end of Wave 2.3")
	assert.Contains(t, wave, "Cancel (from 2.2) now also writes its `status_change` tracking entry and outbox row")
}
