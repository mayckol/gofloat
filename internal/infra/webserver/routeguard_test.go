package webserver

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/middleware"
)

// unguardedPaths are the only routes that may answer without a permission check.
var unguardedPaths = map[string]bool{"/livez": true, "/readyz": true, "/docs": true}

// unguardedRoutes returns "METHOD path" of every route chi.Walk finds without Require among its
// middlewares, except the exempt paths, sorted. Require returns a method value, so every middleware
// it builds has the same code pointer whatever its permission.
func unguardedRoutes(t *testing.T, routes chi.Routes) []string {
	t.Helper()
	requirePointer := reflect.ValueOf(middleware.Require(entity.PermVesselsRead)).Pointer()
	isRequire := func(mw func(http.Handler) http.Handler) bool {
		return reflect.ValueOf(mw).Pointer() == requirePointer
	}
	var unguarded []string
	err := chi.Walk(routes, func(method, route string, _ http.Handler, mws ...func(http.Handler) http.Handler) error {
		if !unguardedPaths[route] && !slices.ContainsFunc(mws, isRequire) {
			unguarded = append(unguarded, method+" "+route)
		}
		return nil
	})
	require.NoError(t, err)
	slices.Sort(unguarded)
	return unguarded
}

// productionRouter is the router built the way cmd/api builds it.
func productionRouter() chi.Routes {
	return newRouter(Options{Routes: LogisticsSitesRoutes(nil)}, &Readiness{}).(chi.Routes)
}

func TestEveryRouteRequiresAPermission(t *testing.T) {
	assert.Empty(t, unguardedRoutes(t, productionRouter()), "routes without middleware.Require")
}

func TestProductionRouterRegistersLogisticsSitesOperations(t *testing.T) {
	var routes []string
	err := chi.Walk(productionRouter(), func(method, path string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, method+" "+path)
		return nil
	})
	require.NoError(t, err)
	for _, route := range []string{
		"GET /api/v1/logistics-sites", "GET /api/v1/logistics-sites/{code}", "POST /api/v1/logistics-sites",
		"PATCH /api/v1/logistics-sites/{code}", "POST /api/v1/logistics-sites/{code}/deactivate", "POST /api/v1/logistics-sites/{code}/reactivate",
	} {
		assert.Contains(t, routes, route)
	}
}

func TestTheRouteGuardNamesEveryUnguardedRouteButTheExactExemptPaths(t *testing.T) {
	ok := func(http.ResponseWriter, *http.Request) {}
	apiRouter := func(routes func(r chi.Router)) chi.Routes {
		return newRouter(Options{Routes: routes}, &Readiness{}).(chi.Routes)
	}
	tests := []struct {
		name   string
		routes chi.Routes
		want   []string
	}{
		{
			name: "unguarded API routes are named by method and path",
			routes: apiRouter(func(r chi.Router) {
				r.Get("/x", ok)
				r.With(middleware.Require(entity.PermVesselsWrite)).Post("/x", ok)
				r.Delete("/y", ok)
			}),
			want: []string{"DELETE /api/v1/y", "GET /api/v1/x"},
		},
		{
			name: "inline With(Require) guards its route",
			routes: apiRouter(func(r chi.Router) {
				r.With(middleware.Require(entity.PermCargoesWrite)).Post("/cargoes", ok)
			}),
		},
		{
			name: "group Use(Require) guards every route of the group",
			routes: apiRouter(func(r chi.Router) {
				r.Group(func(r chi.Router) {
					r.Use(middleware.Require(entity.PermVesselsRead))
					r.Get("/vessels", ok)
					r.Get("/vessels/{id}", ok)
				})
			}),
		},
		{
			name: "only the exact probe and docs paths are exempt",
			routes: func() chi.Routes {
				r := chi.NewRouter()
				for _, path := range []string{"/livez", "/readyz", "/docs", "/livezz", "/docs/x"} {
					r.Get(path, ok)
				}
				return r
			}(),
			want: []string{"GET /docs/x", "GET /livezz"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, unguardedRoutes(t, tt.routes))
		})
	}
}
