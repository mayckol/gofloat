package api

import (
	"fmt"
	"os"
	"regexp"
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
	Headers map[string]any `yaml:"headers"`
	Content map[string]any `yaml:"content"`
}

type operation struct {
	Responses map[string]any `yaml:"responses"`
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
