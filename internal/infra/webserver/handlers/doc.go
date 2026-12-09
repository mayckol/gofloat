// Package handlers holds the route handlers of /api/v1. Each one is Require(permission) -> parse the
// request (internal/dto) -> call the service -> send the answer, and returns every error unchanged for
// httpx.Handle to answer.
package handlers
