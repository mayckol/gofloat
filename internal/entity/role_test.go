package entity

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/pkg/apperr"
)

// TestRolesGrantExactlyTheirRowOfTheTable checks the permission matrix in docs/roles.md.
// Literal expectations catch a misspelled permission as well as an incorrect grant.
func TestRolesGrantExactlyTheirRowOfTheTable(t *testing.T) {
	reads := []Permission{"vessels:read", "cargoes:read", "tracking:read", "logistics-sites:read"}
	permissions := []Permission{
		"vessels:read", "cargoes:read", "tracking:read", "logistics-sites:read", "logistics-sites:write",
		"vessels:write", "vessels:location", "vessels:delete",
		"cargoes:write", "cargoes:status", "tracking:write", "cargoes:all", "internal:read",
	}
	granted := map[string][]Permission{
		"viewer":      reads,
		"tracker":     append([]Permission{"vessels:location", "cargoes:status", "tracking:write", "cargoes:all", "internal:read"}, reads...),
		"operator":    append([]Permission{"cargoes:write", "cargoes:status", "tracking:write"}, reads...),
		"fleet_admin": append([]Permission{"vessels:write", "vessels:location", "vessels:delete", "cargoes:all", "logistics-sites:write", "internal:read"}, reads...),
		"admin":       permissions,
		"superuser":   nil,
	}

	for name, grants := range granted {
		t.Run(name, func(t *testing.T) {
			role := Role(name)
			if grants != nil {
				parsed, err := ParseRole(name)
				require.NoError(t, err)
				require.Equal(t, role, parsed)
			}
			assert.ElementsMatch(t, grants, slices.Collect(maps.Keys(rolePermissions[role])))
			for _, p := range permissions {
				assert.Equal(t, slices.Contains(grants, p), role.Has(p), "permission %q", p)
			}
			assert.False(t, role.Has("ports:read"), "retired permission ports:read")
		})
	}
}

func TestParseRoleRefusesUnknownNames(t *testing.T) {
	for _, name := range []string{"", "superuser", "Admin", "fleet-admin", " viewer"} {
		role, err := ParseRole(name)
		require.ErrorIs(t, err, apperr.ErrValidation, "role %q", name)
		assert.False(t, role.Has(PermVesselsRead), "role %q", name)
	}
}
