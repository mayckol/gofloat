package entity_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// TestRolesGrantExactlyTheirRowOfTheTable checks every role against every permission of
// docs/decisions.md:202-208. The strings are literal, so a typo in a constant fails too.
func TestRolesGrantExactlyTheirRowOfTheTable(t *testing.T) {
	permissions := []string{
		"vessels:read", "cargoes:read", "tracking:read", "facilities:read",
		"vessels:write", "vessels:location", "vessels:delete",
		"cargoes:write", "cargoes:status", "tracking:write", "cargoes:all",
		"facilities:write", "internal:read",
	}
	reads := []string{"vessels:read", "cargoes:read", "tracking:read", "facilities:read"}
	granted := map[string][]string{
		"viewer":      reads,
		"tracker":     append([]string{"vessels:location", "cargoes:status", "tracking:write", "cargoes:all", "internal:read"}, reads...),
		"operator":    append([]string{"cargoes:write", "cargoes:status", "tracking:write"}, reads...),
		"fleet_admin": append([]string{"vessels:write", "vessels:location", "vessels:delete", "cargoes:all", "facilities:write", "internal:read"}, reads...),
		"admin":       permissions,
	}

	for name, grants := range granted {
		role, err := entity.ParseRole(name)
		require.NoError(t, err, "role %q", name)
		for _, p := range permissions {
			assert.Equal(t, slices.Contains(grants, p), role.Has(entity.Permission(p)), "role %q, permission %q", name, p)
		}
	}
}

func TestParseRoleRefusesUnknownNames(t *testing.T) {
	for _, name := range []string{"", "superuser", "Admin", "fleet-admin", " viewer"} {
		role, err := entity.ParseRole(name)
		require.ErrorIs(t, err, apperr.ErrValidation, "role %q", name)
		assert.False(t, role.Has(entity.PermVesselsRead), "role %q", name)
	}
}
