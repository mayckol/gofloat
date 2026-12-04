package logger

import (
	"context"

	"go.uber.org/zap"
)

type identityKey struct{}

// Identity is the caller a request was made by. The access log puts an empty one in the
// context before the handlers run and reads it when they are done, so whatever a later
// handler (the authentication, once it exists) stores here appears in the access line.
// It belongs to one request: a handler fills it from the request's own goroutine, and it is
// not safe for concurrent use.
type Identity struct {
	client string
	role   string
	keyID  string
}

// Set stores who made the request.
func (i *Identity) Set(client, role, keyID string) {
	i.client = client
	i.role = role
	i.keyID = keyID
}

// Fields returns the log fields of the values that are set; an unset value adds none.
func (i *Identity) Fields() []zap.Field {
	values := []struct {
		value string
		field func(string) zap.Field
	}{
		{i.client, Client},
		{i.role, Role},
		{i.keyID, KeyID},
	}
	var fields []zap.Field
	for _, v := range values {
		if v.value != "" {
			fields = append(fields, v.field(v.value))
		}
	}
	return fields
}

// WithIdentity returns a child context that carries a new, empty Identity, and that Identity.
func WithIdentity(ctx context.Context) (context.Context, *Identity) {
	identity := &Identity{}
	return context.WithValue(ctx, identityKey{}, identity), identity
}

// IdentityFromContext returns the Identity ctx carries. A context that carries none gets a
// detached one, so the caller can fill it without a nil check and nothing reads the values.
func IdentityFromContext(ctx context.Context) *Identity {
	identity, ok := ctx.Value(identityKey{}).(*Identity)
	if !ok {
		return &Identity{}
	}
	return identity
}
