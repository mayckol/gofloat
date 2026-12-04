package logger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnIdentitySetThroughTheContextIsSeenByWhoeverPutItThere(t *testing.T) {
	ctx, carrier := WithIdentity(context.Background())

	// What a later handler does: it only has the context.
	IdentityFromContext(ctx).Set("acme", "operator", "k1")

	out, l := bufferedLogger(t, "info")
	l.Info("read on the way out", carrier.Fields()...)
	lines := parseLines(t, out)
	require.Len(t, lines, 1)
	assert.Equal(t, "acme", lines[0]["client"])
	assert.Equal(t, "operator", lines[0]["role"])
	assert.Equal(t, "k1", lines[0]["key_id"])
}

func TestIdentityFieldsHoldOnlyTheValuesThatAreSet(t *testing.T) {
	tests := []struct {
		name                string
		client, role, keyID string
		want                map[string]any
	}{
		{name: "all set", client: "acme", role: "operator", keyID: "k1", want: map[string]any{"client": "acme", "role": "operator", "key_id": "k1"}},
		{name: "only the client", client: "acme", want: map[string]any{"client": "acme"}},
		{name: "only the role", role: "viewer", want: map[string]any{"role": "viewer"}},
		{name: "only the key id", keyID: "k1", want: map[string]any{"key_id": "k1"}},
		{name: "none", want: map[string]any{}},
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
