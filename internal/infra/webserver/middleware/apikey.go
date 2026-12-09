package middleware

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/logger"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// expiryWarningWindow is how long before its expiry a key's responses carry X-API-Key-Expires-At.
const expiryWarningWindow = 14 * 24 * time.Hour

// unknownKeyHash is what the secret of an unknown key_id is compared with, so an unknown id takes
// the same SHA-256 and constant-time compare as a known one and timing does not tell them apart.
var unknownKeyHash = sha256.Sum256([]byte("no key has this hash"))

type apiKeyAuthenticator struct {
	store entity.KeyStore
	now   func() time.Time
}

// NewAPIKeyAuthenticator authenticates the key in the X-API-Key header against store, at the time now
// gives. Every refusal is the same to the caller; the reason goes on one info line, with the key_id
// once the key is well formed, and never with the secret.
func NewAPIKeyAuthenticator(store entity.KeyStore, now func() time.Time) Authenticator {
	return &apiKeyAuthenticator{store: store, now: now}
}

func (a *apiKeyAuthenticator) Authenticate(w http.ResponseWriter, r *http.Request) (entity.Principal, error) {
	header, reason := keyHeader(r.Header)
	if reason != "" {
		return refuseKey(r.Context(), reason, "")
	}
	key, err := entity.ParseKey(header)
	if err != nil {
		return refuseKey(r.Context(), err.Error(), "")
	}
	record, found, err := a.store.Lookup(key.KeyID)
	if err != nil {
		return entity.Principal{}, err
	}
	now := a.now()
	if reason := rejection(key, record, found, now); reason != "" {
		return refuseKey(r.Context(), reason, key.KeyID)
	}
	a.store.MarkUsed(key.KeyID, now)
	if record.ExpiresAt.Sub(now) <= expiryWarningWindow {
		w.Header().Set("X-API-Key-Expires-At", record.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return entity.Principal{
		Kind:                entity.PrincipalClient,
		ID:                  record.ClientID,
		Name:                record.ClientName,
		Role:                record.Role,
		CredentialID:        record.KeyID,
		CredentialExpiresAt: record.ExpiresAt,
	}, nil
}

// keyHeader returns the one X-API-Key value of h, or why there is none. A key in the query string
// is never read.
func keyHeader(h http.Header) (string, string) {
	values := h.Values("X-API-Key")
	if len(values) > 1 {
		return "", "more than one X-API-Key header"
	}
	if len(values) == 0 || values[0] == "" {
		return "", "no API key"
	}
	return values[0], ""
}

// rejection returns why key does not authenticate against record at now, or "" when it does.
// The secret is hashed and compared in constant time before anything else is judged, whether
// the key_id was found or not.
func rejection(key entity.APIKey, record entity.KeyRecord, found bool, now time.Time) string {
	want := unknownKeyHash
	if found {
		want = record.SecretHash
	}
	got := sha256.Sum256(key.Secret[:])
	isSecretRight := subtle.ConstantTimeCompare(got[:], want[:]) == 1
	checks := []struct {
		failed bool
		reason string
	}{
		{!found, "unknown key_id"},
		{!isSecretRight, "wrong secret"},
		{key.Env != record.Env, "env does not match the key"},
		{!now.Before(record.ExpiresAt), "key expired"},
	}
	for _, check := range checks {
		if check.failed {
			return check.reason
		}
	}
	return ""
}

// refuseKey logs why a key was refused and returns the error every refusal shares.
func refuseKey(ctx context.Context, reason, keyID string) (entity.Principal, error) {
	fields := []zap.Field{zap.String("reason", reason)}
	if keyID != "" {
		fields = append(fields, logger.KeyID(keyID))
	}
	logger.FromContext(ctx).Info("api key refused", fields...)
	return entity.Principal{}, apperr.ErrUnauthenticated
}
