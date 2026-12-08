package entity

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// PrincipalKind says what sort of caller a Principal is.
type PrincipalKind string

// PrincipalClient is an API client authenticated by one of its keys, the only kind for now.
const PrincipalClient PrincipalKind = "client"

// Principal is who made a request. Authorization reads only this, never the credential.
type Principal struct {
	Kind PrincipalKind
	// ID is the client id and Name the client name.
	ID   uuid.UUID
	Name string
	Role Role
	// CredentialID is the key_id of the key the request used.
	CredentialID string
	// CredentialExpiresAt is the credential's validity deadline, if it has one.
	CredentialExpiresAt time.Time
}

type principalKey struct{}

// WithPrincipal returns a child context that carries p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the Principal ctx carries, and false when it carries none.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}
