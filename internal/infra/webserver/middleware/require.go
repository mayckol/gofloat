package middleware

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
)

// Require lets a request through only when the role of its Principal grants permission. A request
// with no Principal is answered 401 auth.unauthenticated, and one whose role lacks the permission
// 403 auth.forbidden, both before the handler runs and before the body is read; each is counted in
// http.rejected. It reads only the Principal, never the credential behind it.
//
// It returns a method value, so the route guard test can recognise it among the middlewares chi.Walk
// reports: a closure's code pointer changes when the compiler inlines Require, a method value's does not.
func Require(permission entity.Permission) func(http.Handler) http.Handler {
	return requirement{permission: permission}.wrap
}

type requirement struct {
	permission entity.Permission
}

func (q requirement) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, isAuthenticated := entity.PrincipalFrom(r.Context())
		if !isAuthenticated {
			handlers.WriteProblem(w, http.StatusUnauthorized, "auth.unauthenticated", "Authentication is required.")
			handlers.CountRejected(r.Context(), "auth.unauthenticated")
			return
		}
		if !principal.Role.Has(q.permission) {
			handlers.WriteProblem(w, http.StatusForbidden, "auth.forbidden", "You are not allowed to do this.")
			handlers.CountRejected(r.Context(), "auth.forbidden")
			return
		}
		next.ServeHTTP(w, r)
	})
}
