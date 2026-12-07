package entity_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
)

// The expected keys below were worked out apart from apikey.go: the secret with big.Int.Text(62)
// (letters swapped to the 0-9A-Za-z order) and the checksum with hash/crc32.ChecksumIEEE over
// "gf_test_<key_id>_<secret>".
func TestEncodeWritesTheKeyFormatAndParsesBack(t *testing.T) {
	tests := []struct {
		name string
		key  entity.APIKey
		want string
	}{
		{
			// The secret is 0, so all 43 characters are padding. CRC32 0xd789c119 is 3wiuQD.
			name: "all-zero secret",
			key:  entity.APIKey{Env: "test", KeyID: "000000000000"},
			want: "gf_test_000000000000_0000000000000000000000000000000000000000000" + "3wiuQD",
		},
		{
			// 2^256-1 needs all 43 characters. CRC32 0x0ef13181 needs 5, so the checksum gets one '0'.
			name: "all-0xFF secret",
			key:  entity.APIKey{Env: "test", KeyID: "AbCdEf123456", Secret: [32]byte(bytes.Repeat([]byte{0xFF}, 32))},
			want: "gf_test_AbCdEf123456_yhjskwdA6OZ1AL1YmHWZWm8LLG7HjnuCA2j5rOw8Xp1" + "0GxrMn",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.key.Encode())

			parsed, err := entity.ParseKey(tc.want)
			require.NoError(t, err)
			assert.Equal(t, tc.key, parsed)
		})
	}
}

func TestGenerateKeyMakesDistinctKeysThatParseToTheirParts(t *testing.T) {
	keyIDs := map[string]bool{}
	secrets := map[[32]byte]bool{}
	for _, env := range []string{"live", "test"} {
		for range 50 {
			key, parts, err := entity.GenerateKey(env)
			require.NoError(t, err)
			assert.Len(t, key, len("gf_test__")+12+43+6, "key %d characters long", len(key))

			parsed, err := entity.ParseKey(key)
			require.NoError(t, err)
			assert.Equal(t, parts, parsed)
			assert.Equal(t, env, parsed.Env)

			keyIDs[parts.KeyID] = true
			secrets[parts.Secret] = true
		}
	}
	assert.Len(t, keyIDs, 100, "every generated key_id must be new")
	assert.Len(t, secrets, 100, "every generated secret must be new")
}

func TestGenerateKeyRefusesAnUnknownEnv(t *testing.T) {
	key, _, err := entity.GenerateKey("prod")
	assert.Error(t, err)
	assert.Empty(t, key)
}

func TestParseKeyRefusesKeysThatAreNotWellFormed(t *testing.T) {
	// valid is gf_test_<keyID>_<secret><checksum>, the all-0xFF example above.
	const (
		keyID    = "AbCdEf123456"
		secret   = "yhjskwdA6OZ1AL1YmHWZWm8LLG7HjnuCA2j5rOw8Xp1"
		checksum = "0GxrMn"
		valid    = "gf_test_" + keyID + "_" + secret + checksum
	)
	tests := []struct {
		name string
		key  string
		want error
	}{
		{"wrong prefix", "gx_test_" + keyID + "_" + secret + checksum, entity.ErrMalformedKey},
		{"env prod", "gf_prod_" + keyID + "_" + secret + checksum, entity.ErrMalformedKey},
		{"11-character key_id", "gf_test_" + keyID[:11] + "_" + secret + checksum, entity.ErrMalformedKey},
		{"extra underscore", "gf_test_" + keyID + "_" + secret[:20] + "_" + secret[20:] + checksum, entity.ErrMalformedKey},
		{"non-base62 character", "gf_test_" + keyID + "_" + secret[:20] + "-" + secret[21:] + checksum, entity.ErrMalformedKey},
		{"trailing space", valid + " ", entity.ErrMalformedKey},
		{"empty", "", entity.ErrMalformedKey},
		// 43 'z' hold more than 32 bytes; the checksum 3cpwUy is right for them.
		{"secret over 32 bytes", "gf_test_" + keyID + "_" + strings.Repeat("z", 43) + "3cpwUy", entity.ErrMalformedKey},
		{"one secret character changed", "gf_test_" + keyID + "_Y" + secret[1:] + checksum, entity.ErrBadChecksum},
		{"one checksum character changed", "gf_test_" + keyID + "_" + secret + "0GxrMm", entity.ErrBadChecksum},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := entity.ParseKey(tc.key)

			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, entity.APIKey{}, parsed)
			assert.NotContains(t, err.Error(), keyID[:10], "the error quotes the key_id")
			if tc.key != "" {
				assert.NotContains(t, err.Error(), tc.key, "the error quotes the key")
			}
		})
	}
}
