package webservertest

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
)

// Admin is the Principal AdminAuthenticator admits.
var Admin = entity.Principal{
	Kind:         entity.PrincipalClient,
	ID:           uuid.MustParse("0193a1b2-0000-7000-8000-000000000001"),
	Name:         "test-admin",
	Role:         entity.RoleAdmin,
	CredentialID: "TestAdmin001",
}

// AdminAuthenticator admits every request as Admin, for server tests that are not about authentication.
type AdminAuthenticator struct{}

// Authenticate returns Admin whatever the request carries.
func (AdminAuthenticator) Authenticate(http.ResponseWriter, *http.Request) (entity.Principal, error) {
	return Admin, nil
}
