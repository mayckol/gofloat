package middleware

import (
	"errors"
	"net/http"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// Authenticator tells who made a request from the credential it carries.
type Authenticator interface {
	// Authenticate returns the Principal of r. It fails with an error that wraps apperr.ErrUnavailable
	// when it cannot judge the credential right now, and with any other error when the credential is
	// missing or invalid. On success it may set response headers on w meant for the caller.
	Authenticate(w http.ResponseWriter, r *http.Request) (entity.Principal, error)
}

// Authenticate lets a request through only when a authenticates it. It puts the Principal in the
// request context and fills the access log identity with the client, role and key_id. A refused
// request gets 401 auth.unauthenticated, or 503 auth.unavailable when a cannot judge the credential
// now, and is counted in http.rejected. With a nil a every request is refused: it never fails open.
func Authenticate(a Authenticator) func(http.Handler) http.Handler {
	if a == nil {
		a = refuseAll{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			principal, err := a.Authenticate(w, r)
			if err != nil {
				refuse(w, r, err)
				return
			}
			logger.IdentityFromContext(r.Context()).Set(principal.Name, string(principal.Role), principal.CredentialID)
			next.ServeHTTP(w, r.WithContext(entity.WithPrincipal(r.Context(), principal)))
		})
	}
}

// refuse answers 503 auth.unavailable when the credential could not be judged, and 401 for any
// other error, so an error the authenticator did not plan for still refuses the request.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, apperr.ErrUnavailable) {
		handlers.WriteAuthUnavailable(w)
		handlers.CountRejected(r.Context(), "auth.unavailable")
		return
	}
	handlers.WriteUnauthenticated(w)
	handlers.CountRejected(r.Context(), "auth.unauthenticated")
}

// refuseAll stands in for a missing Authenticator.
type refuseAll struct{}

func (refuseAll) Authenticate(http.ResponseWriter, *http.Request) (entity.Principal, error) {
	return entity.Principal{}, apperr.ErrUnauthenticated
}
