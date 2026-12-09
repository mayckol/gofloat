package database

import (
	"time"

	"github.com/google/uuid"
)

// APIClient is a stored api_clients row. Role is the api_role value as text. DisabledBy is empty
// and DisabledAt nil while the client is active. Times are UTC.
type APIClient struct {
	ID         uuid.UUID
	Name       string
	Role       string
	DisabledAt *time.Time
	DisabledBy string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// APIKey is a stored api_keys row. RevokedBy is empty and RevokedAt nil until the key is revoked;
// LastUsedAt stays nil until a use is written. Times are UTC.
type APIKey struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	SecretHash [32]byte
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	RevokedBy  string
	UpdatedAt  time.Time
	LastUsedAt *time.Time
}

// NewAPIKey is what CreateKey stores. ExpiresAt must be after CreatedAt and at most 90 days later.
type NewAPIKey struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	SecretHash [32]byte
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// LiveKey is a key that may still authenticate: not revoked, not expired and of a client that is
// not disabled, with the name and role of that client.
type LiveKey struct {
	KeyID      string
	Env        string
	ClientID   uuid.UUID
	ClientName string
	Role       string
	SecretHash [32]byte
	ExpiresAt  time.Time
}
