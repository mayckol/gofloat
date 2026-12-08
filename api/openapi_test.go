package api

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// spec holds the openapi.yaml fields these tests read.
type spec struct {
	Servers    []struct{ URL string }          `yaml:"servers"`
	Security   []map[string][]string           `yaml:"security"`
	Paths      map[string]map[string]yaml.Node `yaml:"paths"`
	Components struct {
		SecuritySchemes map[string]securityScheme `yaml:"securitySchemes"`
		Responses       map[string]response       `yaml:"responses"`
		Parameters      map[string]parameter      `yaml:"parameters"`
		Headers         map[string]header         `yaml:"headers"`
		Schemas         map[string]schema         `yaml:"schemas"`
	} `yaml:"components"`
}

type securityScheme struct {
	Type string `yaml:"type"`
	In   string `yaml:"in"`
	Name string `yaml:"name"`
}

type response struct {
	Description string            `yaml:"description"`
	Headers     map[string]header `yaml:"headers"`
	Content     map[string]media  `yaml:"content"`
}

type operation struct {
	ID          string               `yaml:"operationId"`
	Security    yaml.Node            `yaml:"security"`
	Parameters  []reference          `yaml:"parameters"`
	Responses   map[string]reference `yaml:"responses"`
	RequestBody *requestBody         `yaml:"requestBody"`
}

type reference struct {
	Ref string `yaml:"$ref"`
}

type requestBody struct {
	Required bool             `yaml:"required"`
	Content  map[string]media `yaml:"content"`
}

type media struct {
	Schema schema `yaml:"schema"`
}

type header struct {
	reference `yaml:",inline"`
	Required  bool   `yaml:"required"`
	Schema    schema `yaml:"schema"`
}

type parameter struct {
	Name     string `yaml:"name"`
	In       string `yaml:"in"`
	Required bool   `yaml:"required"`
	Schema   schema `yaml:"schema"`
}

type schema struct {
	reference            `yaml:",inline"`
	Type                 any               `yaml:"type"`
	Pattern              string            `yaml:"pattern"`
	Required             []string          `yaml:"required"`
	Properties           map[string]schema `yaml:"properties"`
	AdditionalProperties *bool             `yaml:"additionalProperties"`
	Enum                 []string          `yaml:"enum"`
	Default              any               `yaml:"default"`
	Min                  any               `yaml:"minimum"`
	Max                  any               `yaml:"maximum"`
	MaxLength            int               `yaml:"maxLength"`
	MultipleOf           float64           `yaml:"multipleOf"`
	Items                *schema           `yaml:"items"`
	AllOf                []schema          `yaml:"allOf"`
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

type logisticsSiteOperationContract struct {
	method, path, id, success, result, input string
	params, headers                          []string
	problems                                 map[string]string
}

func TestLogisticsSitesOperationsDocumentTheirHTTPContract(t *testing.T) {
	var s spec
	loadYAML(t, "openapi.yaml", &s)
	require.NotEmpty(t, s.Servers)
	assert.Equal(t, "/api/v1", s.Servers[0].URL)
	for _, tc := range []logisticsSiteOperationContract{
		{
			method: "get", path: "/logistics-sites", id: "listLogisticsSites", success: "200", result: "LogisticsSitePage",
			params:   []string{"LogisticsSiteKind", "IncludeInactive", "LogisticsSiteCursor", "LogisticsSiteLimit"},
			problems: map[string]string{"422": "validation.failed"},
		},
		{
			method: "post", path: "/logistics-sites", id: "createLogisticsSite", success: "201", result: "LogisticsSite", input: "CreateLogisticsSite",
			headers: []string{"ETag", "Location"},
			problems: map[string]string{
				"400": "request.malformed", "409": "logistics_site.code_taken", "413": "request.too_large", "422": "validation.failed",
			},
		},
		{
			method: "get", path: "/logistics-sites/{code}", id: "getLogisticsSite", success: "200", result: "LogisticsSite",
			params: []string{"LogisticsSiteCode", "IncludeInactive"}, headers: []string{"ETag"},
			problems: map[string]string{"404": "logistics_site.not_found", "422": "validation.failed"},
		},
		{
			method: "patch", path: "/logistics-sites/{code}", id: "updateLogisticsSite", success: "200", result: "LogisticsSite", input: "PatchLogisticsSite",
			params: []string{"LogisticsSiteCode", "LogisticsSiteIfMatch"}, headers: []string{"ETag"},
			problems: map[string]string{
				"400": "request.malformed", "404": "logistics_site.not_found", "409": "logistics_site.name_taken", "412": "precondition.failed",
				"413": "request.too_large", "422": "validation.failed", "428": "precondition.required",
			},
		},
		{
			method: "post", path: "/logistics-sites/{code}/deactivate", id: "deactivateLogisticsSite", success: "200", result: "LogisticsSite",
			params: []string{"LogisticsSiteCode", "LogisticsSiteIfMatch"}, headers: []string{"ETag"},
			problems: map[string]string{"404": "logistics_site.not_found", "412": "precondition.failed", "428": "precondition.required"},
		},
		{
			method: "post", path: "/logistics-sites/{code}/reactivate", id: "reactivateLogisticsSite", success: "200", result: "LogisticsSite",
			params: []string{"LogisticsSiteCode", "LogisticsSiteIfMatch"}, headers: []string{"ETag"},
			problems: map[string]string{
				"404": "logistics_site.not_found", "409": "logistics_site.name_taken", "412": "precondition.failed", "428": "precondition.required",
			},
		},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			node, found := s.Paths[tc.path][tc.method]
			require.True(t, found, "operation missing")
			var op operation
			require.NoError(t, node.Decode(&op))
			assert.Equal(t, tc.id, op.ID, "operation ID used by client generators")
			assert.Zero(t, op.Security.Kind, "Logistics site operations inherit the required API key")
			assert.Equal(t, "#/components/responses/Unauthorized", op.Responses["401"].Ref)
			assert.Equal(t, "#/components/responses/Forbidden", op.Responses["403"].Ref)
			assertLogisticsSitesOperationParameters(t, op, tc.params)
			assertLogisticsSitesSuccess(t, s, op.Responses[tc.success], tc)
			assertLogisticsSitesProblems(t, s, op, tc.problems)
			if tc.input == "" {
				assert.Nil(t, op.RequestBody)
				return
			}
			require.NotNil(t, op.RequestBody)
			assert.True(t, op.RequestBody.Required)
			assert.Equal(t, "#/components/schemas/"+tc.input, op.RequestBody.Content["application/json"].Schema.Ref)
			malformed := s.Components.Responses[strings.TrimPrefix(op.Responses["400"].Ref, "#/components/responses/")]
			assert.Contains(t, malformed.Description, "Literal null")
		})
	}
	assert.Contains(t, s.Components.Responses["LogisticsSiteCreateConflict"].Description, "logistics_site.name_taken")
	assert.Contains(t, s.Components.Responses["LogisticsSiteCreateValidation"].Description, "logistics_site.owner_not_found")
}

func assertLogisticsSitesOperationParameters(t *testing.T, op operation, names []string) {
	t.Helper()
	var want []reference
	for _, name := range names {
		want = append(want, reference{Ref: "#/components/parameters/" + name})
	}
	assert.ElementsMatch(t, want, op.Parameters)
}

func assertLogisticsSitesSuccess(t *testing.T, s spec, ref reference, tc logisticsSiteOperationContract) {
	t.Helper()
	response, found := s.Components.Responses[strings.TrimPrefix(ref.Ref, "#/components/responses/")]
	require.True(t, found, "missing success response %s", tc.success)
	assert.Equal(t, "#/components/schemas/"+tc.result, response.Content["application/json"].Schema.Ref)
	wantRefs := map[string]string{"ETag": "LogisticsSiteETag", "Location": "LogisticsSiteLocation"}
	var names []string
	for name := range response.Headers {
		names = append(names, name)
	}
	assert.ElementsMatch(t, tc.headers, names)
	for _, name := range tc.headers {
		assert.Equal(t, "#/components/headers/"+wantRefs[name], response.Headers[name].Ref)
		assert.True(t, s.Components.Headers[wantRefs[name]].Required)
	}
}

func assertLogisticsSitesProblems(t *testing.T, s spec, op operation, problems map[string]string) {
	t.Helper()
	for status, code := range problems {
		ref := op.Responses[status].Ref
		problem, found := s.Components.Responses[strings.TrimPrefix(ref, "#/components/responses/")]
		require.True(t, found, "missing %s response", status)
		assert.Contains(t, problem.Description, code)
		want := "Problem"
		if status == "422" {
			want = "ValidationProblem"
		}
		assert.Equal(t, "#/components/schemas/"+want, problem.Content["application/problem+json"].Schema.Ref)
	}
}

func TestLogisticsSitesSchemasMatchObjectPayloadsAndCatalogResponses(t *testing.T) {
	var s spec
	loadYAML(t, "openapi.yaml", &s)
	schemas := s.Components.Schemas
	editable := map[string]string{
		"name": "LogisticsSiteName", "kind": "LogisticsSiteKind", "latitude": "LogisticsSiteLatitude", "longitude": "LogisticsSiteLongitude",
	}
	create := map[string]string{"code": "LogisticsSiteCode", "unlocode": "", "owner_client_id": ""}
	for field, ref := range editable {
		create[field] = ref
	}
	for name, fields := range map[string]map[string]string{"CreateLogisticsSite": create, "PatchLogisticsSite": editable} {
		t.Run(name, func(t *testing.T) {
			object := schemas[name]
			assert.Equal(t, "object", object.Type)
			require.NotNil(t, object.AdditionalProperties)
			assert.False(t, *object.AdditionalProperties)
			assert.Len(t, object.Properties, len(fields))
			for field, ref := range fields {
				property, found := object.Properties[field]
				require.True(t, found, "missing %s", field)
				if ref != "" {
					assert.Equal(t, "#/components/schemas/"+ref, property.Ref)
				} else {
					assert.Equal(t, []any{"string", "null"}, property.Type)
				}
			}
		})
	}
	assert.ElementsMatch(t, []string{"code", "name", "kind", "latitude", "longitude"}, schemas["CreateLogisticsSite"].Required)
	assert.Empty(t, schemas["PatchLogisticsSite"].Required)
	assert.Equal(t, 200, schemas["LogisticsSiteName"].MaxLength)

	site := schemas["LogisticsSite"]
	assert.Equal(t, "object", site.Type)
	assert.ElementsMatch(t, strings.Fields("code unlocode name kind latitude longitude owner_client_id version created_at updated_at created_by updated_by deactivated_at deactivated_by"), site.Required)
	for _, field := range site.Required {
		assert.Contains(t, site.Properties, field)
	}
	page := schemas["LogisticsSitePage"]
	assert.ElementsMatch(t, []string{"data", "next_cursor"}, page.Required)
	assert.Equal(t, "array", page.Properties["data"].Type)
	require.NotNil(t, page.Properties["data"].Items)
	assert.Equal(t, "#/components/schemas/LogisticsSite", page.Properties["data"].Items.Ref)
	assert.Equal(t, []any{"string", "null"}, page.Properties["next_cursor"].Type)
	assertLogisticsSitesValidationSchema(t, schemas["ValidationProblem"])
}

func assertLogisticsSitesValidationSchema(t *testing.T, validation schema) {
	t.Helper()
	require.Len(t, validation.AllOf, 2)
	assert.Equal(t, "#/components/schemas/Problem", validation.AllOf[0].Ref)
	fields := validation.AllOf[1]
	assert.Contains(t, fields.Required, "errors")
	errors := fields.Properties["errors"]
	assert.Equal(t, "array", errors.Type)
	require.NotNil(t, errors.Items)
	assert.ElementsMatch(t, []string{"field", "message"}, errors.Items.Required)
	assert.Equal(t, "string", errors.Items.Properties["field"].Type)
	assert.Equal(t, "string", errors.Items.Properties["message"].Type)
}

func TestLogisticsSitesParameterSchemasDocumentFiltersAndQuotedVersions(t *testing.T) {
	var s spec
	loadYAML(t, "openapi.yaml", &s)
	for _, tc := range []struct {
		component, name, in, ref string
		required                 bool
	}{
		{"LogisticsSiteCode", "code", "path", "LogisticsSiteCode", true},
		{"LogisticsSiteKind", "kind", "query", "LogisticsSiteKind", false},
		{"LogisticsSiteCursor", "cursor", "query", "", false},
		{"LogisticsSiteLimit", "limit", "query", "", false},
		{"IncludeInactive", "include_inactive", "query", "", false},
		{"LogisticsSiteIfMatch", "If-Match", "header", "LogisticsSiteETag", true},
	} {
		param := s.Components.Parameters[tc.component]
		assert.Equal(t, tc.name, param.Name)
		assert.Equal(t, tc.in, param.In)
		assert.Equal(t, tc.required, param.Required)
		if tc.ref != "" {
			assert.Equal(t, "#/components/schemas/"+tc.ref, param.Schema.Ref)
		}
	}
	params, schemas := s.Components.Parameters, s.Components.Schemas
	limit := params["LogisticsSiteLimit"].Schema
	assert.Equal(t, "integer", limit.Type)
	assert.Equal(t, 1, limit.Min)
	assert.Equal(t, 100, limit.Max)
	assert.Equal(t, 20, limit.Default)
	assert.Equal(t, "string", params["LogisticsSiteCursor"].Schema.Type)
	assert.Equal(t, "boolean", params["IncludeInactive"].Schema.Type)
	assert.Equal(t, false, params["IncludeInactive"].Schema.Default)
	assert.ElementsMatch(t, []string{"seaport", "airport", "terminal", "warehouse", "depot"}, schemas["LogisticsSiteKind"].Enum)
	assert.Equal(t, "#/components/schemas/LogisticsSiteETag", s.Components.Headers["LogisticsSiteETag"].Schema.Ref)
	assert.Equal(t, `^"[1-9][0-9]*"$`, schemas["LogisticsSiteETag"].Pattern)
	assert.Equal(t, "string", s.Components.Headers["LogisticsSiteLocation"].Schema.Type)

	for name, bound := range map[string]int{"LogisticsSiteLatitude": 90, "LogisticsSiteLongitude": 180} {
		coordinate := schemas[name]
		assert.Equal(t, "number", coordinate.Type)
		assert.Equal(t, -bound, coordinate.Min)
		assert.Equal(t, bound, coordinate.Max)
		assert.Equal(t, 0.000001, coordinate.MultipleOf)
	}
}
