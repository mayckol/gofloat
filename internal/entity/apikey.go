package entity

import (
	"crypto/rand"
	"errors"
	"fmt"
	"hash/crc32"
	"math/big"
	"slices"
	"strings"
)

// An API key reads gf_<env>_<key_id>_<secret><checksum>:
//   - env is live or test;
//   - key_id is 12 base62 characters, the public id of the key;
//   - secret is 32 random bytes as 43 base62 characters, left-padded with '0';
//   - checksum is the CRC32 (IEEE) of everything before it as 6 base62 characters, left-padded with '0',
//     so a mistyped key is refused without a lookup.
//
// deploy/nginx/default.conf matches the same shape to rate-limit by key_id.
const base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// keyEnvs are the environments a key can be issued for.
var keyEnvs = []string{"live", "test"}

var keyIDSpace = new(big.Int).Exp(big.NewInt(62), big.NewInt(12), nil)

// The errors ParseKey returns. They never quote the key, which may hold a real secret.
var (
	ErrMalformedKey = errors.New("malformed API key")
	ErrBadChecksum  = errors.New("API key checksum does not match")
)

// APIKey is an API key split into its parts.
type APIKey struct {
	Env    string
	KeyID  string
	Secret [32]byte
}

// GenerateKey makes a new key for env with a random key_id and secret. It returns the key as the
// client sends it, and its parts.
func GenerateKey(env string) (string, APIKey, error) {
	if !slices.Contains(keyEnvs, env) {
		return "", APIKey{}, fmt.Errorf("unknown key env %q: want live or test", env)
	}
	id, err := rand.Int(rand.Reader, keyIDSpace)
	if err != nil {
		return "", APIKey{}, fmt.Errorf("generate key_id: %w", err)
	}
	key := APIKey{Env: env, KeyID: encodeBase62(id, 12)}
	_, _ = rand.Read(key.Secret[:])
	return key.Encode(), key, nil
}

// Encode writes the key as the client sends it, checksum included.
func (k APIKey) Encode() string {
	body := "gf_" + k.Env + "_" + k.KeyID + "_" + encodeBase62(new(big.Int).SetBytes(k.Secret[:]), 43)
	return body + checksumOf(body)
}

// ParseKey splits a key into its parts. It returns ErrMalformedKey when the key does not have the
// shape of a key, and ErrBadChecksum when the checksum does not match the rest of it.
func ParseKey(s string) (APIKey, error) {
	parts := strings.Split(s, "_")
	if !hasKeyShape(parts) {
		return APIKey{}, ErrMalformedKey
	}
	body, checksum := s[:len(s)-6], s[len(s)-6:]
	if checksumOf(body) != checksum {
		return APIKey{}, ErrBadChecksum
	}
	key := APIKey{Env: parts[1], KeyID: parts[2]}
	if !decodeSecret(parts[3][:43], &key.Secret) {
		return APIKey{}, ErrMalformedKey
	}
	return key, nil
}

// hasKeyShape reports whether the parts of a key split on '_' are gf, an env, a key_id and the
// secret followed by the checksum.
func hasKeyShape(parts []string) bool {
	return len(parts) == 4 &&
		parts[0] == "gf" &&
		slices.Contains(keyEnvs, parts[1]) &&
		isBase62(parts[2], 12) &&
		isBase62(parts[3], 49)
}

func isBase62(s string, length int) bool {
	return len(s) == length && strings.Trim(s, base62Alphabet) == ""
}

func checksumOf(body string) string {
	return encodeBase62(big.NewInt(int64(crc32.ChecksumIEEE([]byte(body)))), 6)
}

// decodeSecret reads 43 base62 characters into secret. It fails when they hold more than 32 bytes.
func decodeSecret(s string, secret *[32]byte) bool {
	n := new(big.Int)
	base := big.NewInt(62)
	for i := range len(s) {
		n.Mul(n, base).Add(n, big.NewInt(int64(strings.IndexByte(base62Alphabet, s[i]))))
	}
	if n.BitLen() > 8*len(secret) {
		return false
	}
	n.FillBytes(secret[:])
	return true
}

// encodeBase62 writes n in width base62 characters, left-padded with '0'. n must fit in width.
func encodeBase62(n *big.Int, width int) string {
	out := []byte(strings.Repeat("0", width))
	rest := new(big.Int).Set(n)
	base := big.NewInt(62)
	digit := new(big.Int)
	for i := width - 1; i >= 0 && rest.Sign() > 0; i-- {
		rest.DivMod(rest, base, digit)
		out[i] = base62Alphabet[digit.Int64()]
	}
	return string(out)
}
