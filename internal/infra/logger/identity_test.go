package logger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each field is set in one row and missing in the other.
func TestIdentityFieldsHoldOnlyTheValuesThatAreSet(t *testing.T) {
	tests := []struct {
		name                string
		client, role, keyID string
		want                map[string]any
	}{
		{name: "client and key id without a role", client: "acme", keyID: "k1", want: map[string]any{"client": "acme", "key_id": "k1"}},
		{name: "only the role", role: "viewer", want: map[string]any{"role": "viewer"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			identity := &Identity{}
			identity.Set(tt.client, tt.role, tt.keyID)
			out, l := bufferedLogger(t, "info")

			l.Info("line", identity.Fields()...)

			lines := parseLines(t, out)
			require.Len(t, lines, 1)
			got := map[string]any{}
			for _, key := range []string{"client", "role", "key_id"} {
				if value, ok := lines[0][key]; ok {
					got[key] = value
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAContextWithoutAnIdentityGivesADetachedOneThatLeaksNowhere(t *testing.T) {
	IdentityFromContext(context.Background()).Set("acme", "operator", "k1")

	assert.Empty(t, IdentityFromContext(context.Background()).Fields())
}
