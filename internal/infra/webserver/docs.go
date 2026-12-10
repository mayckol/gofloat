package webserver

import (
	"encoding/json"
	"net/http"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/mayckol/gofloat/api"
)

// Swagger UI is loaded from a pinned CDN build, checked by its integrity hash. The spec is written into
// the page itself, so /docs stays the one documentation path (A8): there is no /docs/openapi.yaml.
const docsHead = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>gofloat API</title>
<link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui.css"
  integrity="sha384-z/AtSaOHGn5MJ5auAHXUypohywlIWLBZo1jeGmhdpVIbCnFhxAH92cwdV41oyINc" crossorigin="anonymous">
</head>
<body>
<div id="swagger-ui"></div>
<script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui-bundle.js"
  integrity="sha384-fUpRgC19yPykTqzdrUbdAg8NTiu16NEKf9U12J+IJWCg8/1mEI8f2+PEIz60Wyd+" crossorigin="anonymous"></script>
<script>
SwaggerUIBundle({dom_id: "#swagger-ui", spec: `

const docsTail = `});
</script>
</body>
</html>
`

// docsPage is built once. json.Marshal escapes <, > and &, so the spec cannot end the script element.
var docsPage = sync.OnceValues(func() ([]byte, error) {
	var spec any
	if err := yaml.Unmarshal(api.Spec, &spec); err != nil {
		return nil, err
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	return append(append([]byte(docsHead), specJSON...), docsTail...), nil
})

// Docs serves Swagger UI for api/openapi.yaml. Like /livez, it needs no key.
func Docs(w http.ResponseWriter, _ *http.Request) error {
	page, err := docsPage()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err = w.Write(page)
	return err
}
