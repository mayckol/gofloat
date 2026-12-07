package entity

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/pkg/apperr"
)

// ErrKeysUnavailable is what KeyStore.Lookup returns while it holds no fresh list of keys.
// It wraps apperr.ErrUnavailable: the caller should retry, the key is not judged.
var ErrKeysUnavailable = fmt.Errorf("api keys not loaded: %w", apperr.ErrUnavailable)

// KeyRecord is one usable API key with the client it belongs to. Only the SHA-256 of the
// secret is kept, never the secret.
type KeyRecord struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	ClientName string
	Role       Role
	SecretHash [32]byte
	ExpiresAt  time.Time
}

// KeyStore finds API keys by key_id without a database query per request.
type KeyStore interface {
	// Lookup returns the record of keyID, and false when no usable key has that id.
	// It fails with ErrKeysUnavailable when it has no fresh list of keys.
	Lookup(keyID string) (KeyRecord, bool, error)
	// MarkUsed records that keyID authenticated a request at the given time.
	MarkUsed(keyID string, at time.Time)
}
