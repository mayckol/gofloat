// Package service holds the use cases. It reads and writes through the repositories and maps their
// errors onto the apperr kinds.
package service

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/database"
	"github.com/mayckol/gofloat/internal/infra/database/repository"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// MaxKeyTTL is the longest life of a key, and the life a key gets when none is asked for.
const MaxKeyTTL = 90 * 24 * time.Hour

// clientNamePattern is the api_clients_name_format check of migration 000002.
var clientNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

var errTTLOutOfRange = fmt.Errorf("%w: the TTL must be above 0 and at most 90d", apperr.ErrValidation)

// checkWriteCredential rechecks the request's key in the live snapshot before a write can commit.
func checkWriteCredential(keys entity.KeyStore, p entity.Principal, now time.Time) error {
	if p.CredentialID == "" {
		return nil
	}
	record, found, err := keys.Lookup(p.CredentialID)
	if err != nil {
		return err
	}
	if !found || record.ClientID != p.ID || !now.Before(record.ExpiresAt) {
		return apperr.ErrUnauthenticated
	}
	return nil
}

// APIAccess creates and disables API clients and issues and revokes their keys. Rows are never
// deleted, and a second disable or revoke keeps the first one's time and person.
type APIAccess struct {
	repo *repository.APIAccessRepository
}

// NewAPIAccess returns the service on repo.
func NewAPIAccess(repo *repository.APIAccessRepository) *APIAccess {
	return &APIAccess{repo: repo}
}

// CreateClient stores an active client called name with role, under a new UUIDv7.
func (s *APIAccess) CreateClient(ctx context.Context, name, role string) (database.APIClient, error) {
	if !clientNamePattern.MatchString(name) {
		return database.APIClient{}, fmt.Errorf("%w: a client name is 1 to 64 lowercase letters, digits or '-'", apperr.ErrValidation)
	}
	parsedRole, err := entity.ParseRole(role)
	if err != nil {
		return database.APIClient{}, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return database.APIClient{}, fmt.Errorf("generate client id: %w", err)
	}
	client, err := s.repo.CreateClient(ctx, id, name, string(parsedRole))
	if errors.Is(err, database.ErrUniqueViolation) {
		return database.APIClient{}, fmt.Errorf("%w: a client named %q already exists", apperr.ErrConflict, name)
	}
	return client, err
}

// DisableClient disables the client called name on behalf of by. disabledNow is false when it was
// already disabled; it then comes back unchanged.
func (s *APIAccess) DisableClient(ctx context.Context, name, by string) (client database.APIClient, disabledNow bool, err error) {
	if err := requirePerson(by); err != nil {
		return database.APIClient{}, false, err
	}
	client, disabledNow, err = s.repo.DisableClient(ctx, name, by)
	if errors.Is(err, database.ErrNotFound) {
		return database.APIClient{}, false, fmt.Errorf("%w: no client named %q", apperr.ErrNotFound, name)
	}
	return client, disabledNow, err
}

// NewKey is what CreateKey is asked for. Env is live or test; TTL is read by ParseKeyTTL.
type NewKey struct {
	ClientName string
	Env        string
	TTL        string
}

// CreateKey issues a key to an active client. It returns the key as the client sends it, which is
// never stored, and the stored row, which holds only the SHA-256 of the secret bytes.
func (s *APIAccess) CreateKey(ctx context.Context, req NewKey) (string, database.APIKey, error) {
	ttl, err := ParseKeyTTL(req.TTL)
	if err != nil {
		return "", database.APIKey{}, err
	}
	text, key, err := entity.GenerateKey(req.Env)
	if err != nil {
		return "", database.APIKey{}, err
	}
	client, err := s.activeClient(ctx, req.ClientName)
	if err != nil {
		return "", database.APIKey{}, err
	}
	now := time.Now().UTC()
	stored, err := s.repo.CreateKey(ctx, database.NewAPIKey{
		KeyID:      key.KeyID,
		Env:        key.Env,
		ClientID:   client.ID,
		SecretHash: sha256.Sum256(key.Secret[:]),
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
	})
	// Clients are never deleted, so the client found above was disabled since.
	if errors.Is(err, database.ErrNotFound) {
		return "", database.APIKey{}, clientDisabled(req.ClientName)
	}
	if err != nil {
		return "", database.APIKey{}, err
	}
	return text, stored, nil
}

func (s *APIAccess) activeClient(ctx context.Context, name string) (database.APIClient, error) {
	client, err := s.repo.ClientByName(ctx, name)
	if errors.Is(err, database.ErrNotFound) {
		return database.APIClient{}, fmt.Errorf("%w: no client named %q", apperr.ErrNotFound, name)
	}
	if err != nil {
		return database.APIClient{}, err
	}
	if client.DisabledAt != nil {
		return database.APIClient{}, clientDisabled(name)
	}
	return client, nil
}

func clientDisabled(name string) error {
	return fmt.Errorf("%w: client %q is disabled", apperr.ErrConflict, name)
}

// RevokeKey revokes the key keyID on behalf of by. revokedNow is false when it was already
// revoked; it then comes back unchanged.
func (s *APIAccess) RevokeKey(ctx context.Context, keyID, by string) (key database.APIKey, revokedNow bool, err error) {
	if err := requirePerson(by); err != nil {
		return database.APIKey{}, false, err
	}
	key, revokedNow, err = s.repo.RevokeKey(ctx, keyID, by)
	if errors.Is(err, database.ErrNotFound) {
		return database.APIKey{}, false, fmt.Errorf("%w: no key with key_id %q", apperr.ErrNotFound, keyID)
	}
	return key, revokedNow, err
}

// ParseKeyTTL reads the life of a new key: a Go duration (720h) or whole days (30d). Empty means
// MaxKeyTTL. It must be above 0 and at most MaxKeyTTL.
func ParseKeyTTL(s string) (time.Duration, error) {
	if s == "" {
		return MaxKeyTTL, nil
	}
	ttl, err := parseDuration(s)
	if err != nil {
		return 0, err
	}
	if ttl <= 0 || ttl > MaxKeyTTL {
		return 0, errTTLOutOfRange
	}
	return ttl, nil
}

func parseDuration(s string) (time.Duration, error) {
	days, isDays := strings.CutSuffix(s, "d")
	if !isDays {
		ttl, err := time.ParseDuration(s)
		if err != nil {
			return 0, notADuration(s)
		}
		return ttl, nil
	}
	n, err := strconv.Atoi(days)
	if err != nil {
		return 0, notADuration(s)
	}
	// Checked before the multiplication, which a huge count would overflow.
	if n > 90 {
		return 0, errTTLOutOfRange
	}
	return time.Duration(n) * 24 * time.Hour, nil
}

func notADuration(s string) error {
	return fmt.Errorf("%w: the TTL %q is neither a duration like 720h nor whole days like 30d", apperr.ErrValidation, s)
}

func requirePerson(by string) error {
	if strings.TrimSpace(by) == "" {
		return fmt.Errorf("%w: --by must name the person doing it", apperr.ErrValidation)
	}
	return nil
}
