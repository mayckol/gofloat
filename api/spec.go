// Package api holds the OpenAPI 3.1 contract of the HTTP API.
package api

import _ "embed"

// Spec is api/openapi.yaml, served by Swagger UI at /docs.
//
//go:embed openapi.yaml
var Spec []byte
