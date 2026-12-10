package httpx

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"regexp"
)

// idempotencyKeyFormat is 1 to 255 printable ASCII characters, as the idempotency_keys CHECK.
var idempotencyKeyFormat = regexp.MustCompile(`^[ -~]{1,255}$`)

// IdempotencyKey reads the optional Idempotency-Key header (Q16). Without it, key is empty and the body
// is not touched. With it, bodyHash is the SHA-256 of the raw body, every byte counted, and the body is
// left to be read again by Decode. A key that is empty, too long, not printable ASCII or sent twice is a
// 400; an oversized body is a 413.
func IdempotencyKey(r *http.Request) (key string, bodyHash []byte, err error) {
	values := r.Header.Values("Idempotency-Key")
	if len(values) == 0 {
		return "", nil, nil
	}
	if len(values) > 1 || !idempotencyKeyFormat.MatchString(values[0]) {
		return "", nil, malformed(nil, "The Idempotency-Key header must be one value of 1 to 255 printable ASCII characters.")
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return "", nil, decodeError(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	hash := sha256.Sum256(raw)
	return values[0], hash[:], nil
}
